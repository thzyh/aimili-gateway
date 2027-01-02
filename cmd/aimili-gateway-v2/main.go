package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/thzyh/aimili-gateway/internal/auth"
	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/api"
	"github.com/thzyh/aimili-gateway/internal/v2/inbound"
	"github.com/thzyh/aimili-gateway/internal/v2/pool"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/subscription"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
	"github.com/thzyh/aimili-gateway/internal/v2/updater"
	"github.com/thzyh/aimili-gateway/internal/webassets"
)

var (
	buildVersion = "v2.6.0-dev"
	buildCommit  = "dev"
	buildTime    = "unknown"
)

func main() {
	showVersion := flag.Bool("version", false, "print gateway build version and exit")
	dataDir := flag.String("data-dir", "/var/lib/aimili-gateway", "persistent state directory")
	httpsAddr := flag.String("https-addr", ":443", "HTTPS control panel listen address")
	httpAddr := flag.String("http-addr", ":80", "HTTP ACME challenge & redirect listen address (empty to disable)")
	domain := flag.String("domain", "", "public domain for automatic ACME HTTPS + Hysteria2 cert")
	publicHost := flag.String("public-host", "", "public IPv4/host for client subscriptions")
	memLimitMiB := flag.Int64("mem-limit-mib", 95, "Go soft memory limit in MiB")
	flag.Parse()

	if *showVersion {
		fmt.Printf("aimili-gateway %s (commit=%s built=%s)\n", buildVersion, buildCommit, buildTime)
		return
	}

	if *memLimitMiB > 0 {
		debug.SetMemoryLimit(*memLimitMiB << 20)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		log.Fatalf("create data-dir: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(*dataDir, "gateway.db"))
	if err != nil {
		log.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()

	// Ensure initial admin account exists (first boot prints generated password once to stderr/journal).
	if _, err := st.GetAdmin(ctx); errors.Is(err, store.ErrAdminNotFound) {
		initPass, gerr := subscription.GenerateRandomHex(12)
		if gerr != nil {
			log.Fatalf("generate initial admin password: %v", gerr)
		}
		hash, herr := auth.HashPassword([]byte(initPass))
		if herr != nil {
			log.Fatalf("hash initial admin password: %v", herr)
		}
		now := time.Now().UTC()
		if cerr := st.CreateAdmin(ctx, store.Admin{
			Username:          "admin",
			PasswordHash:      []byte(hash),
			CreatedAt:         now,
			SecurityUpdatedAt: now,
		}); cerr == nil {
			log.Printf("[INIT] created default administrator account: username=admin (initial password saved in %s/initial-admin.txt)", *dataDir)
			_ = os.WriteFile(filepath.Join(*dataDir, "initial-admin.txt"), []byte("username=admin\npassword="+initPass+"\n"), 0o600)
		}
	}

	routerCfg, err := st.GetV2RouterSettings(ctx)
	if err != nil {
		log.Fatalf("load router settings: %v", err)
	}
	if err := api.EnsureInboundSlots(ctx, st, routerCfg.SlotCount); err != nil {
		log.Fatalf("ensure inbound slots: %v", err)
	}
	subCfg, err := api.EnsureSubscriptionConfig(ctx, st, *domain, *publicHost)
	if err != nil {
		log.Fatalf("ensure subscription config: %v", err)
	}

	effectiveDomain := subCfg.Domain
	if *domain != "" {
		effectiveDomain = *domain
	}
	certMgr, err := tlsutil.NewCertManager(*dataDir, effectiveDomain, subCfg.PublicHost)
	if err != nil {
		log.Fatalf("init cert manager: %v", err)
	}
	if subCfg.CFEnabled && strings.TrimSpace(subCfg.CFDomain) != "" {
		certMgr.UpdateDomains(effectiveDomain, subCfg.CFDomain)
	}

	limiter := tunnel.NewConcurrencyLimiter(2, 1, 32)
	memGuard := tunnel.NewMemoryGuard(96)
	provider := tunnel.NewGovpnProvider(tunnel.GovpnOptions{
		PreferSoftEther: true,
		PreferOpenVPN:   routerCfg.TrafficBillingMode == "bidirectional",
		AllowOpenVPN:    true,
		Limiter:         limiter,
	})

	collector := pool.NewCollector(nil, nil)
	poolMgr := pool.NewManager(pool.ManagerOptions{
		Capacity:        routerCfg.PoolCapacity,
		CooldownBaseMin: routerCfg.CooldownBaseMin,
		Collector:       collector,
		Provider:        provider,
		Store:           st,
		Limiter:         limiter,
		MemoryGuard:     memGuard,
	})
	if err := poolMgr.LoadState(ctx); err != nil {
		log.Printf("[WARN] load pool state: %v", err)
	}

	slotRouter := router.NewSlotRouter(provider, router.Options{
		DefaultSlotCount:        routerCfg.SlotCount,
		StandbyMode:             router.StandbyMode(routerCfg.StandbyMode),
		SharedStandbySize:       routerCfg.SharedStandbySize,
		MaxSessionAge:           time.Duration(routerCfg.MaxSessionAgeMin) * time.Minute,
		HealthyInterval:         time.Duration(routerCfg.HealthyIntervalSec) * time.Second,
		DegradedInterval:        time.Duration(routerCfg.DegradedIntervalSec) * time.Second,
		FailThreshold:           routerCfg.FailThreshold,
		IdleNoiseCheckDuration:  2 * time.Second,
		MaxIdleNoiseBytesPerSec: int64(routerCfg.MaxIdleNoiseKBps) * 1024,
		Limiter:                 limiter,
		MemoryGuard:       memGuard,
		Supplier:          poolMgr,
		OnNodeFailed: func(nodeID, reason string) {
			poolMgr.RecordFailure(context.Background(), nodeID, reason)
		},
		OnNodeSucceeded: func(nodeID, exitIP string, ttfb time.Duration) {
			poolMgr.RecordSuccess(context.Background(), nodeID, exitIP, ttfb)
		},
		OnSlotNodeBound: func(slotID, nodeID, exitIP, reason string) {
			if nodeID != "" {
				_ = st.UpdateV2SlotLastNode(context.Background(), slotID, nodeID)
			}
		},
		OnTunnelRetired: func(nodeID string, lifeSeconds int64) {
			poolMgr.RecordNodeLifetime(context.Background(), nodeID, lifeSeconds)
		},
	})
	defer slotRouter.Close()
	collector.FallbackDialContext = slotRouter.DialThroughAnyActive

	inboundEng := inbound.NewEngine(slotRouter, inbound.EngineOptions{
		ListenAddr:         "0.0.0.0",
		SocksUser:          subCfg.SocksUser,
		SocksPass:          subCfg.SocksPass,
		SocksPublicEnabled: subCfg.SocksPublicEnabled,
		SocksAllowlist:     subCfg.SocksAllowlist,
		Hy2UpMbps:          subCfg.Hy2UpMbps,
		Hy2DownMbps:        subCfg.Hy2DownMbps,
		CertMgr:            certMgr,
	})
	defer inboundEng.Close()
	certMgr.SetOnCertUpdated(func() {
		log.Printf("[TLS] ACME certificate updated; reloading active Hysteria2 slots")
		inboundEng.ReloadHysteria2Slots()
	})

	if slots, err := st.ListV2InboundSlots(ctx); err == nil {
		for _, sl := range slots {
			if sl.DesiredCountry != "" {
				_ = slotRouter.SetSlotDesiredCountry(sl.SlotID, sl.DesiredCountry)
			}
			if sl.LastNodeID != "" {
				_ = slotRouter.SetSlotLastNodeID(sl.SlotID, sl.LastNodeID)
			}
		}
		if err := inboundEng.ApplySlots(ctx, slots); err != nil {
			log.Printf("[WARN] apply inbound slots: %v", err)
		}
	}

	bInfo := updater.BuildInfo{
		Version:   buildVersion,
		Commit:    buildCommit,
		BuildTime: buildTime,
	}
	ghToken := subCfg.GitHubToken
	if ghToken == "" {
		ghToken = os.Getenv("GITHUB_TOKEN")
	}
	updMgr := updater.NewManager(updater.Options{
		Info:  bInfo,
		Repo:  subCfg.GitHubRepo,
		Token: ghToken,
		OnRestart: func() {
			log.Printf("[UPDATER] exiting cleanly for systemd automatic restart...")
			stop()
		},
	})

	// Fast boot & decoupled background loops:
	// 1) Immediately restore persisted active exits from SQLite history before waiting for a full upstream CSV refresh;
	// 2) Keep high-priority 20s exit maintenance completely independent from slow 20m candidate pool refreshes.
	go func() {
		t0 := time.Now()
		slotRouter.MaintainOnce(ctx)
		snap := slotRouter.Snapshot()
		activeCnt := 0
		for _, sl := range snap.Slots {
			if sl.Active != nil {
				activeCnt++
			}
		}
		log.Printf("[ROUTER] fast boot restore ready: active=%d/%d shared_standbys=%d elapsed=%s",
			activeCnt, snap.ActiveSlotCount, len(snap.SharedStandbys), time.Since(t0).Round(time.Millisecond))

		maintTicker := time.NewTicker(20 * time.Second)
		defer maintTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-maintTicker.C:
				slotRouter.MaintainOnce(ctx)
			}
		}
	}()

	go func() {
		t0 := time.Now()
		list, err := poolMgr.Refresh(ctx)
		if err != nil {
			log.Printf("[WARN] initial pool refresh: %v", err)
		} else {
			log.Printf("[POOL] initial refresh ready: candidates=%d elapsed=%s", len(list), time.Since(t0).Round(time.Millisecond))
			slotRouter.MaintainOnce(ctx)
		}

		replenishTicker := time.NewTicker(60 * time.Second)
		sessionsTicker := time.NewTicker(5 * time.Minute)
		refreshTicker := time.NewTicker(20 * time.Minute)
		defer replenishTicker.Stop()
		defer sessionsTicker.Stop()
		defer refreshTicker.Stop()

		lastAutoReplenish := make(map[string]time.Time)
		for {
			select {
			case <-ctx.Done():
				return
			case <-replenishTicker.C:
				if memGuard.AllowLowPriority() != nil {
					continue
				}
				needFull, starveCC := poolMgr.NeedsReplenishment(slotRouter.DesiredCountries())
				now := time.Now()
				if needFull {
					if now.Sub(lastAutoReplenish["*"]) >= 3*time.Minute {
						lastAutoReplenish["*"] = now
						if cands, rerr := poolMgr.Refresh(ctx); rerr == nil {
							log.Printf("[POOL] low-water auto-replenished full pool: candidates=%d", len(cands))
							slotRouter.MaintainOnce(ctx)
						}
					}
				} else if starveCC != "" {
					if now.Sub(lastAutoReplenish[starveCC]) >= 3*time.Minute {
						lastAutoReplenish[starveCC] = now
						if cands, added, rerr := poolMgr.RefreshCountry(ctx, starveCC); rerr == nil {
							log.Printf("[POOL] low-water auto-replenished country=%s: added=%d total=%d", starveCC, added, len(cands))
							slotRouter.MaintainOnce(ctx)
						}
					}
				}
			case <-sessionsTicker.C:
				if memGuard.AllowLowPriority() == nil {
					_, _ = poolMgr.RefreshSessionsOnly(ctx)
				}
			case <-refreshTicker.C:
				now := time.Now().UTC()
				_, _, _ = st.PruneExpiredV2Caches(ctx, now.Add(-24*time.Hour), now)
				if memGuard.AllowLowPriority() == nil {
					if cands, rerr := poolMgr.Refresh(ctx); rerr == nil {
						log.Printf("[POOL] scheduled refresh complete: candidates=%d", len(cands))
					}
				}
			}
		}
	}()

	uiHandler := webassets.Handler(webassets.Options{})
	apiSrv := api.NewServer(api.ServerConfig{
		Store:       st,
		Provider:    provider,
		Router:      slotRouter,
		Pool:        poolMgr,
		Inbound:     inboundEng,
		CertMgr:     certMgr,
		Updater:     updMgr,
		BuildInfo:   bInfo,
		DataDir:     *dataDir,
		StaticUI:    uiHandler,
		SSEInterval: 3 * time.Second,
		SecureCook:  true,
		StartedAt:   time.Now().UTC(),
	})

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				apiSrv.SampleHostTraffic(ctx)
			}
		}
	}()

	httpsSrv := &http.Server{
		Addr:              *httpsAddr,
		Handler:           apiSrv,
		TLSConfig:         certMgr.TLSConfig(),
		ErrorLog:          log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 10 * time.Second,
	}

	var httpSrv *http.Server
	if *httpAddr != "" {
		httpSrv = &http.Server{
			Addr: *httpAddr,
			Handler: certMgr.HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqHost := strings.ToLower(strings.TrimSpace(r.Host))
				if h, _, err := net.SplitHostPort(reqHost); err == nil {
					reqHost = h
				}
				dom := certMgr.Domain()
				if dom != "" && reqHost != dom {
					// When a domain is configured, reject bare-IP or unknown-host HTTP probes
					// without redirecting so scanners cannot discover the configured domain.
					http.NotFound(w, r)
					return
				}
				target := "https://" + r.Host + r.URL.RequestURI()
				http.Redirect(w, r, target, http.StatusMovedPermanently)
			})),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			log.Printf("[HTTP] listening on %s (ACME HTTP-01 + HTTPS redirect)", *httpAddr)
			if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("[HTTP] stopped: %v", err)
			}
		}()
	}

	go func() {
		log.Printf("[HTTPS] Aimili Gateway v2 listening on %s (slots=%d, standby=%s, acme=%t)",
			*httpsAddr, routerCfg.SlotCount, routerCfg.StandbyMode, certMgr.HasACME())
		if err := httpsSrv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("https server failed: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[SHUTDOWN] draining Aimili Gateway v2...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	apiSrv.SampleHostTraffic(shutCtx)
	_ = httpsSrv.Shutdown(shutCtx)
	if httpSrv != nil {
		_ = httpSrv.Shutdown(shutCtx)
	}
}
