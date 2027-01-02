package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/thzyh/aimili-gateway/internal/auth"
	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/inbound"
	"github.com/thzyh/aimili-gateway/internal/v2/pool"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/subscription"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
	"github.com/thzyh/aimili-gateway/internal/v2/updater"
)

const (
	sessionCookieName = "agw_v2_session"
	sessionTTL        = 7 * 24 * time.Hour
	basePublicPort    = 24000
	baseSocksPort     = 25000
)

// ServerConfig wires all v2 single-binary components into the HTTP + SSE control plane.
type ServerConfig struct {
	Store       *store.Store
	Provider    tunnel.Provider
	Router      *router.SlotRouter
	Pool        *pool.Manager
	Inbound     *inbound.Engine
	CertMgr     *tlsutil.CertManager
	Updater     *updater.Manager
	BuildInfo   updater.BuildInfo
	DataDir     string
	StaticUI    http.Handler
	SSEInterval time.Duration
	SecureCook  bool
	StartedAt   time.Time
}

// SpeedtestRecord wraps a speedtest result with a human-friendly diagnosis label.
type SpeedtestRecord struct {
	tunnel.SpeedtestResult
	TTFBMs    int64  `json:"ttfb_ms"`
	Diagnosis string `json:"diagnosis"`
}

// Server serves /healthz, /sub/{token}, /api/v2/* (REST + SSE), and the embedded Vue SPA.
type Server struct {
	cfg     ServerConfig
	mux     *http.ServeMux
	opMu    sync.Mutex
	started time.Time

	speedMu                 sync.RWMutex
	slotSpeedtests          map[string]SpeedtestRecord
	standbySpeedtests       map[string]SpeedtestRecord
	sharedStandbySpeedtests map[string]SpeedtestRecord
	candSpeedtests          map[string]SpeedtestRecord

	cfState        *cfPreferredState
	ipInspectState *ipInspectState
	loginGuard     *loginGuard
	hostTraffic    *HostTrafficTracker
}

// NewServer constructs the v2 HTTP + SSE control-plane router.
func NewServer(cfg ServerConfig) *Server {
	if cfg.SSEInterval <= 0 {
		cfg.SSEInterval = 3 * time.Second
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now().UTC()
	}
	s := &Server{
		cfg:                     cfg,
		mux:                     http.NewServeMux(),
		started:                 cfg.StartedAt,
		slotSpeedtests:          make(map[string]SpeedtestRecord),
		standbySpeedtests:       make(map[string]SpeedtestRecord),
		sharedStandbySpeedtests: make(map[string]SpeedtestRecord),
		candSpeedtests:          make(map[string]SpeedtestRecord),
		cfState:                 newCFPreferredState(),
		ipInspectState:          newIPInspectState(),
		loginGuard:              newLoginGuard(),
		hostTraffic:             NewHostTrafficTracker(cfg.Store),
	}
	if cfg.Store != nil {
		s.ipInspectState.loadFromStore(cfg.Store)
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.isRequestHostAllowed(r) {
		http.NotFound(w, r)
		return
	}
	hasACME := s.cfg.CertMgr != nil && s.cfg.CertMgr.HasACME()
	applySecurityHeaders(w, hasACME)
	if r.Body != nil && !strings.HasPrefix(r.URL.Path, "/ws/") && r.URL.Path != "/api/v2/nettest/up" {
		r.Body = http.MaxBytesReader(w, r.Body, defaultMaxBody)
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /sub/{token}", s.handleSubscriptionDownload)
	s.mux.HandleFunc("GET /ws/{id}", s.handleWSProxy)

	s.mux.HandleFunc("POST /api/v2/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v2/auth/logout", s.requireAuth(s.handleLogout))
	s.mux.HandleFunc("GET /api/v2/auth/me", s.requireAuth(s.handleMe))
	s.mux.HandleFunc("POST /api/v2/auth/password", s.requireAuth(s.handleChangePassword))
	s.mux.HandleFunc("GET /api/v2/auth/sessions", s.requireAuth(s.handleSessionsList))
	s.mux.HandleFunc("DELETE /api/v2/auth/sessions/{id}", s.requireAuth(s.handleSessionRevoke))
	s.mux.HandleFunc("POST /api/v2/auth/sessions/revoke-others", s.requireAuth(s.handleSessionsRevokeOthers))

	s.mux.HandleFunc("GET /api/v2/nettest/ping", s.requireAuth(s.handleNettestPing))
	s.mux.HandleFunc("GET /api/v2/nettest/down", s.requireAuth(s.handleNettestDown))
	s.mux.HandleFunc("POST /api/v2/nettest/up", s.requireAuth(s.handleNettestUp))

	s.mux.HandleFunc("GET /api/v2/overview", s.requireAuth(s.handleOverview))
	s.mux.HandleFunc("GET /api/v2/events", s.requireAuth(s.handleSSE))

	s.mux.HandleFunc("POST /api/v2/slots/speedtest-all", s.requireAuth(s.handleSlotSpeedtestAll))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/replace", s.requireAuth(s.handleSlotReplace))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/swap", s.requireAuth(s.handleSlotSwap))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/check", s.requireAuth(s.handleSlotCheck))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/refresh", s.requireAuth(s.handleSlotForceRefresh))
	s.mux.HandleFunc("PUT /api/v2/slots/{id}/country", s.requireAuth(s.handleSlotCountry))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/protocol", s.requireAuth(s.handleSlotProtocol))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/speedtest", s.requireAuth(s.handleSlotSpeedtest))
	s.mux.HandleFunc("GET /api/v2/slots/{id}/share", s.requireAuth(s.handleSlotShare))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/standby/assign", s.requireAuth(s.handleStandbyAssign))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/standby/speedtest", s.requireAuth(s.handleStandbySpeedtest))
	s.mux.HandleFunc("POST /api/v2/slots/{id}/standby/retry", s.requireAuth(s.handleStandbyRetry))

	s.mux.HandleFunc("POST /api/v2/standby/mode", s.requireAuth(s.handleStandbyMode))
	s.mux.HandleFunc("POST /api/v2/standby/shared/{id}/replace", s.requireAuth(s.handleSharedStandbyReplace))
	s.mux.HandleFunc("POST /api/v2/standby/shared/{id}/speedtest", s.requireAuth(s.handleSharedStandbySpeedtest))

	s.mux.HandleFunc("GET /api/v2/candidates", s.requireAuth(s.handleCandidatesList))
	s.mux.HandleFunc("GET /api/v2/candidates/countries", s.requireAuth(s.handleCandidateCountries))
	s.mux.HandleFunc("POST /api/v2/candidates/refresh", s.requireAuth(s.handleCandidatesRefresh))
	s.mux.HandleFunc("POST /api/v2/candidates/{id}/favorite", s.requireAuth(s.handleCandidateFavorite))
	s.mux.HandleFunc("POST /api/v2/candidates/{id}/speedtest", s.requireAuth(s.handleCandidateSpeedtest))

	s.mux.HandleFunc("GET /api/v2/favorites", s.requireAuth(s.handleFavoritesList))
	s.mux.HandleFunc("PATCH /api/v2/favorites/{id}", s.requireAuth(s.handleFavoriteNoteUpdate))
	s.mux.HandleFunc("POST /api/v2/cooldowns/clear", s.requireAuth(s.handleCooldownClear))

	s.mux.HandleFunc("GET /api/v2/socks5h", s.requireAuth(s.handleSocksPool))
	s.mux.HandleFunc("GET /api/v2/socks5h/export", s.requireAuth(s.handleSocksExport))
	s.mux.HandleFunc("PUT /api/v2/socks5h/policy", s.requireAuth(s.handleSocksPolicyUpdate))
	s.mux.HandleFunc("POST /api/v2/socks5h/authorize-current", s.requireAuth(s.handleSocksAuthorizeCurrent))
	s.mux.HandleFunc("POST /api/v2/socks5h/rotate-credentials", s.requireAuth(s.handleSocksRotateCreds))

	s.mux.HandleFunc("GET /api/v2/recovery", s.requireAuth(s.handleRecoveryGet))
	s.mux.HandleFunc("PUT /api/v2/recovery", s.requireAuth(s.handleRecoveryPut))
	s.mux.HandleFunc("POST /api/v2/host-traffic/official/test", s.requireAuth(s.handleOfficialTrafficTest))

	s.mux.HandleFunc("GET /api/v2/updates", s.requireAuth(s.handleUpdatesStatus))
	s.mux.HandleFunc("POST /api/v2/updates/check", s.requireAuth(s.handleUpdatesCheck))
	s.mux.HandleFunc("POST /api/v2/updates/apply", s.requireAuth(s.handleUpdatesApply))
	s.mux.HandleFunc("POST /api/v2/updates/rollback", s.requireAuth(s.handleUpdatesRollback))
	s.mux.HandleFunc("PUT /api/v2/updates/config", s.requireAuth(s.handleUpdatesConfig))
	s.mux.HandleFunc("GET /api/v2/system/backup", s.requireAuth(s.handleSystemBackup))

	s.mux.HandleFunc("GET /api/v2/subscriptions/info", s.requireAuth(s.handleSubscriptionInfo))
	s.mux.HandleFunc("PUT /api/v2/subscriptions/settings", s.requireAuth(s.handleSubscriptionSettings))
	s.mux.HandleFunc("GET /api/v2/cf/preferred-ips", s.requireAuth(s.handleCFPreferredIPs))
	s.mux.HandleFunc("GET /api/v2/ip/inspect", s.requireAuth(s.handleIPInspect))
	s.mux.HandleFunc("GET /api/v2/ip/keys", s.requireAuth(s.handleIPKeysGet))
	s.mux.HandleFunc("POST /api/v2/ip/keys", s.requireAuth(s.handleIPKeysPost))
	s.mux.HandleFunc("DELETE /api/v2/ip/keys/{id}", s.requireAuth(s.handleIPKeyDelete))
	s.mux.HandleFunc("POST /api/v2/ip/keys/test", s.requireAuth(s.handleIPKeyTest))
	s.mux.HandleFunc("PUT /api/v2/ip/keys", s.requireAuth(s.handleIPKeysPut))

	if s.cfg.StaticUI != nil {
		s.mux.Handle("/", s.cfg.StaticUI)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": "v2",
		"uptime":  int64(time.Since(s.started).Seconds()),
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := verifySameOrigin(r); err != nil {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
		if s.cfg.Store == nil {
			next(w, r)
			return
		}
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		tokenHash := sha256.Sum256([]byte(cookie.Value))
		sess, err := s.cfg.Store.GetSession(r.Context(), tokenHash, time.Now().UTC())
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		_ = s.cfg.Store.TouchSessionActivity(r.Context(), sess.ID, time.Now().UTC(), extractClientIP(r), sanitizeUserAgent(r.UserAgent()))
		next(w, r)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := verifySameOrigin(r); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	clientIP := extractClientIP(r)
	if ok, wait := s.loginGuard.checkAllowed(clientIP); !ok {
		mins := int(wait.Minutes()) + 1
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("登录失败次数过多，请 %d 分钟后再试", mins))
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	admin, err := s.cfg.Store.GetAdmin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "尚未初始化管理员账户")
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Username), []byte(admin.Username)) != 1 {
		s.loginGuard.recordFailure(clientIP)
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	// Serialize Argon2id verification to prevent concurrent 64 MiB spikes on 512 MiB VPS.
	select {
	case s.loginGuard.argonSem <- struct{}{}:
		defer func() { <-s.loginGuard.argonSem }()
	case <-r.Context().Done():
		writeErr(w, http.StatusRequestTimeout, "登录验证超时，请重试")
		return
	}
	ok, err := auth.VerifyPassword(string(admin.PasswordHash), []byte(body.Password))
	// Argon2id temporarily allocates 64 MiB; release it promptly on 512 MiB VPS.
	go func() {
		runtime.GC()
		debug.FreeOSMemory()
	}()
	if err != nil || !ok {
		s.loginGuard.recordFailure(clientIP)
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	s.loginGuard.recordSuccess(clientIP)

	rawToken := make([]byte, 32)
	rawCSRF := make([]byte, 32)
	_, _ = rand.Read(rawToken)
	_, _ = rand.Read(rawCSRF)
	tokenStr := base64.RawURLEncoding.EncodeToString(rawToken)
	csrfStr := base64.RawURLEncoding.EncodeToString(rawCSRF)

	now := time.Now().UTC()
	if err := s.cfg.Store.CreateSession(r.Context(), store.Session{
		TokenHash:     sha256.Sum256([]byte(tokenStr)),
		CSRFTokenHash: sha256.Sum256([]byte(csrfStr)),
		ClientIP:      clientIP,
		UserAgent:     sanitizeUserAgent(r.UserAgent()),
		CreatedAt:     now,
		LastActiveAt:  now,
		ExpiresAt:     now.Add(sessionTTL),
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建会话失败")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tokenStr,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SecureCook,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"username":   admin.Username,
		"csrf_token": csrfStr,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" && s.cfg.Store != nil {
		hash := sha256.Sum256([]byte(cookie.Value))
		_ = s.cfg.Store.RevokeSession(r.Context(), hash)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SecureCook,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	username := "admin"
	if s.cfg.Store != nil {
		if admin, err := s.cfg.Store.GetAdmin(r.Context()); err == nil {
			username = admin.Username
		}
	}
	usingInitial := false
	if strings.TrimSpace(s.cfg.DataDir) != "" {
		if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "initial-admin.txt")); err == nil {
			usingInitial = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username":               username,
		"using_initial_password": usingInitial,
	})
}

// OverviewPayload is the unified telemetry & slot snapshot returned by GET /api/v2/overview and SSE.
type OverviewPayload struct {
	Host                    HostTelemetry              `json:"host"`
	HostTraffic             HostTrafficSummary         `json:"host_traffic"`
	Router                  router.RouterSnapshot      `json:"router"`
	InboundBySlot           map[string]InboundPublic   `json:"inbound_by_slot"`
	CandidateStats          CandidateStats             `json:"candidate_stats"`
	SlotSpeedtests          map[string]SpeedtestRecord `json:"slot_speedtests,omitempty"`
	StandbySpeedtests       map[string]SpeedtestRecord `json:"standby_speedtests,omitempty"`
	SharedStandbySpeedtests map[string]SpeedtestRecord `json:"shared_standby_speedtests,omitempty"`
	CandidateSpeedtests     map[string]SpeedtestRecord `json:"candidate_speedtests,omitempty"`
	HasACME                 bool                       `json:"has_acme"`
	Domain                  string                     `json:"domain,omitempty"`
	Version                 string                     `json:"version,omitempty"`
	Timestamp               time.Time                  `json:"timestamp"`
}

// InboundPublic exposes non-sensitive inbound metadata for UI display (never leaks private keys).
type InboundPublic struct {
	SlotID     string `json:"slot_id"`
	Protocol   string `json:"protocol"`
	PublicPort int    `json:"public_port"`
	SocksPort  int    `json:"socks_port,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// CandidateStats summarizes pool health for the header and dashboard cards.
type CandidateStats struct {
	Total       int    `json:"total"`
	Capacity    int    `json:"capacity"`
	Residential int    `json:"residential"`
	Favorites   int    `json:"favorites"`
	VerifiedL2  int    `json:"verified_l2"`
	Cooldown    int    `json:"cooldown"`
	Revision    uint64 `json:"revision"`
}

func (s *Server) buildOverview(ctx context.Context) OverviewPayload {
	var rSnap router.RouterSnapshot
	if s.cfg.Router != nil {
		rSnap = s.cfg.Router.Snapshot()
		if s.cfg.Pool != nil {
			for i := range rSnap.Slots {
				if rSnap.Slots[i].Active != nil {
					rSnap.Slots[i].Active.OfficialSessions = s.cfg.Pool.OfficialSessionsByID(rSnap.Slots[i].Active.NodeID)
				}
				if rSnap.Slots[i].DedicatedStandby != nil {
					rSnap.Slots[i].DedicatedStandby.OfficialSessions = s.cfg.Pool.OfficialSessionsByID(rSnap.Slots[i].DedicatedStandby.NodeID)
				}
			}
			for i := range rSnap.SharedStandbys {
				rSnap.SharedStandbys[i].OfficialSessions = s.cfg.Pool.OfficialSessionsByID(rSnap.SharedStandbys[i].NodeID)
			}
		}
	}

	inMap := make(map[string]InboundPublic)
	if s.cfg.Store != nil {
		if slots, err := s.cfg.Store.ListV2InboundSlots(ctx); err == nil {
			for _, sl := range slots {
				inMap[sl.SlotID] = InboundPublic{
					SlotID:     sl.SlotID,
					Protocol:   sl.Protocol,
					PublicPort: sl.PublicPort,
					SocksPort:  sl.SocksPort,
					Enabled:    sl.Enabled,
				}
			}
		}
	}

	var stats CandidateStats
	if s.cfg.Pool != nil {
		cands := s.cfg.Pool.Candidates()
		stats.Total = len(cands)
		stats.Capacity = s.cfg.Pool.Capacity()
		stats.Revision = s.cfg.Pool.Revision()
		for _, c := range cands {
			if c.IPClass == pool.IPClassResidential {
				stats.Residential++
			}
			if c.Favorite {
				stats.Favorites++
			}
			if c.L2Verified {
				stats.VerifiedL2++
			}
			if c.InCooldown {
				stats.Cooldown++
			}
		}
	} else if s.cfg.Store != nil {
		if rcfg, err := s.cfg.Store.GetV2RouterSettings(ctx); err == nil && rcfg.PoolCapacity > 0 {
			stats.Capacity = rcfg.PoolCapacity
		}
	}
	if stats.Capacity <= 0 {
		stats.Capacity = 72
	}

	var hasACME bool
	var domain string
	if s.cfg.CertMgr != nil {
		hasACME = s.cfg.CertMgr.HasACME()
		domain = s.cfg.CertMgr.Domain()
	}

	s.speedMu.RLock()
	slotSpd := make(map[string]SpeedtestRecord, len(s.slotSpeedtests))
	for k, v := range s.slotSpeedtests {
		slotSpd[k] = v
	}
	stSpd := make(map[string]SpeedtestRecord, len(s.standbySpeedtests))
	for k, v := range s.standbySpeedtests {
		stSpd[k] = v
	}
	sharedSpd := make(map[string]SpeedtestRecord, len(s.sharedStandbySpeedtests))
	for k, v := range s.sharedStandbySpeedtests {
		sharedSpd[k] = v
	}
	candSpd := make(map[string]SpeedtestRecord, len(s.candSpeedtests))
	for k, v := range s.candSpeedtests {
		candSpd[k] = v
	}
	s.speedMu.RUnlock()

	var hostTraffic HostTrafficSummary
	if s.hostTraffic != nil {
		hostTraffic = s.hostTraffic.Snapshot(ctx)
	}

	return OverviewPayload{
		Host:                    ReadHostTelemetry(s.started),
		HostTraffic:             hostTraffic,
		Router:                  rSnap,
		InboundBySlot:           inMap,
		CandidateStats:          stats,
		SlotSpeedtests:          slotSpd,
		StandbySpeedtests:       stSpd,
		SharedStandbySpeedtests: sharedSpd,
		CandidateSpeedtests:     candSpd,
		HasACME:                 hasACME,
		Domain:                  domain,
		Version:                 s.cfg.BuildInfo.Version,
		Timestamp:               time.Now().UTC(),
	}
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildOverview(r.Context()))
}

// handleSSE pushes lightweight overview deltas on a single low-frequency SSE connection (default 3s).
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sendFrame := func() bool {
		payload := s.buildOverview(r.Context())
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: overview\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendFrame() {
		return
	}
	ticker := time.NewTicker(s.cfg.SSEInterval)
	defer ticker.Stop()
	authTicker := time.NewTicker(30 * time.Second)
	defer authTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-authTicker.C:
			if s.cfg.Store != nil {
				if _, ok := s.currentRequestSession(r); !ok {
					return
				}
			}
		case <-ticker.C:
			if !sendFrame() {
				return
			}
		}
	}
}

func (s *Server) clearSlotSpeedtest(slotID string) {
	s.speedMu.Lock()
	delete(s.slotSpeedtests, slotID)
	s.speedMu.Unlock()
}

func (s *Server) handleSlotReplace(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	var req struct {
		NodeID  string `json:"node_id"`
		Country string `json:"country"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	cand, err := s.resolveCandidate(r.Context(), req.NodeID, req.Country)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "未找到可用候选节点："+humanizeTunnelError(err))
		return
	}
	snap, err := s.cfg.Router.ReplaceSlot(r.Context(), slotID, cand)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "替换节点失败（原健康出口已保留）："+humanizeTunnelError(err))
		return
	}
	s.clearSlotSpeedtest(slotID)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSlotSwap(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	var req struct {
		StandbyNodeID string `json:"standby_node_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	snap, err := s.cfg.Router.SwapWithStandbyNode(slotID, req.StandbyNodeID)
	if err != nil {
		writeErr(w, http.StatusConflict, "热备互换失败："+humanizeTunnelError(err))
		return
	}
	s.clearSlotSpeedtest(slotID)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSlotProtocol(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	var req struct {
		Protocol string `json:"protocol"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	proto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if proto != "vless_reality" && proto != "hysteria2" {
		writeErr(w, http.StatusBadRequest, "仅支持 vless_reality / hysteria2 协议（SOCKS5H 请使用专用代理池端口）")
		return
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()

	slots, err := s.cfg.Store.ListV2InboundSlots(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var target *store.V2InboundSlot
	for i := range slots {
		if slots[i].SlotID == slotID {
			target = &slots[i]
			break
		}
	}
	if target == nil {
		writeErr(w, http.StatusNotFound, "未找到对应出口入站配置")
		return
	}
	target.Protocol = proto
	target.UpdatedAt = time.Now().UTC()

	if s.cfg.Inbound != nil {
		if err := s.cfg.Inbound.ReloadSlot(r.Context(), *target); err != nil {
			writeErr(w, http.StatusInternalServerError, "单槽协议热切换失败: "+err.Error())
			return
		}
	}
	if err := s.cfg.Store.UpsertV2InboundSlot(r.Context(), *target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, InboundPublic{
		SlotID:     target.SlotID,
		Protocol:   target.Protocol,
		PublicPort: target.PublicPort,
		SocksPort:  target.SocksPort,
		Enabled:    target.Enabled,
	})
}

func (s *Server) handleSlotSpeedtest(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	rec, err := s.runSlotSpeedtest(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "测速失败："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleStandbyMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StandbyMode       string `json:"standby_mode"`
		SharedStandbySize *int   `json:"shared_standby_size"`
		SlotCount         *int   `json:"slot_count"`
		PoolCapacity      *int   `json:"pool_capacity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	cur, err := s.cfg.Store.GetV2RouterSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	prevSlots := cur.SlotCount
	prevShared := cur.SharedStandbySize
	prevMode := cur.StandbyMode

	if strings.TrimSpace(req.StandbyMode) != "" {
		mode := strings.ToLower(strings.TrimSpace(req.StandbyMode))
		if mode != string(router.StandbyModeShared) && mode != string(router.StandbyModeDedicated) {
			writeErr(w, http.StatusBadRequest, "热备模式仅支持 shared 或 dedicated")
			return
		}
		cur.StandbyMode = mode
	}
	if req.SharedStandbySize != nil {
		if *req.SharedStandbySize < 1 || *req.SharedStandbySize > 4 {
			writeErr(w, http.StatusBadRequest, "共享热备池预热条数需在 1～4 之间")
			return
		}
		cur.SharedStandbySize = *req.SharedStandbySize
	}
	if req.SlotCount != nil {
		if *req.SlotCount < 1 || *req.SlotCount > 8 {
			writeErr(w, http.StatusBadRequest, "活跃出口槽位数需在 1～8 之间")
			return
		}
		cur.SlotCount = *req.SlotCount
	}
	if req.PoolCapacity != nil {
		if *req.PoolCapacity < 16 || *req.PoolCapacity > 200 {
			writeErr(w, http.StatusBadRequest, "候选节点池容量上限需在 16～200 之间")
			return
		}
		cur.PoolCapacity = *req.PoolCapacity
	}
	if cur.PoolCapacity <= 0 {
		cur.PoolCapacity = 72
	}
	cur.UpdatedAt = time.Now().UTC()

	if err := s.cfg.Router.SetSlotCount(cur.SlotCount); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.cfg.Router.SetStandbyMode(router.StandbyMode(cur.StandbyMode), cur.SharedStandbySize); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.cfg.Pool != nil {
		cur.PoolCapacity = s.cfg.Pool.SetCapacity(cur.PoolCapacity)
	}
	if cur.SlotCount != prevSlots {
		if err := EnsureInboundSlots(r.Context(), s.cfg.Store, cur.SlotCount); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if s.cfg.Inbound != nil {
			slots, err := s.cfg.Store.ListV2InboundSlots(r.Context())
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if err := s.cfg.Inbound.ApplySlots(r.Context(), slots); err != nil {
				writeErr(w, http.StatusInternalServerError, "应用入站槽位变更失败："+err.Error())
				return
			}
		}
	}
	if err := s.cfg.Store.SaveV2RouterSettings(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.cfg.Router != nil && (cur.SlotCount > prevSlots || cur.SharedStandbySize > prevShared || cur.StandbyMode != prevMode) {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s.cfg.Router.MaintainOnce(bgCtx)
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"slot_count":          cur.SlotCount,
		"standby_mode":        cur.StandbyMode,
		"shared_standby_size": cur.SharedStandbySize,
		"pool_capacity":       cur.PoolCapacity,
	})
}

func (s *Server) handleCandidatesList(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Pool == nil {
		writeJSON(w, http.StatusOK, []pool.CandidateEntry{})
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Pool.Candidates())
}

func (s *Server) handleCandidatesRefresh(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Pool == nil {
		writeErr(w, http.StatusServiceUnavailable, "候选池未初始化")
		return
	}
	var req struct {
		Country string `json:"country"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	country := strings.ToUpper(strings.TrimSpace(req.Country))

	var (
		list  []pool.CandidateEntry
		added int
		err   error
	)
	if country != "" {
		list, added, err = s.cfg.Pool.RefreshCountry(r.Context(), country)
	} else {
		list, err = s.cfg.Pool.Refresh(r.Context())
		added = len(list)
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "刷新候选池失败："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":      len(list),
		"added":      added,
		"country":    country,
		"candidates": list,
		"countries":  s.cfg.Pool.CountryStats(),
	})
}

func (s *Server) handleCandidateFavorite(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	var req struct {
		Enabled  bool   `json:"enabled"`
		IP       string `json:"ip"`
		HostName string `json:"host_name"`
		Country  string `json:"country"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if req.IP == "" {
		req.IP = nodeID
	}
	if err := s.cfg.Pool.SetFavorite(r.Context(), store.V2Favorite{
		NodeID:   nodeID,
		IP:       req.IP,
		HostName: req.HostName,
		Country:  req.Country,
		Note:     req.Note,
	}, req.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": nodeID, "favorite": req.Enabled})
}

func (s *Server) handleCandidateSpeedtest(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	cand, err := s.resolveCandidate(r.Context(), nodeID, "")
	if err != nil {
		writeErr(w, http.StatusNotFound, "候选节点不存在")
		return
	}
	sess, err := s.cfg.Provider.Dial(r.Context(), cand)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "临时隧道拨号失败："+humanizeTunnelError(err))
		return
	}
	defer sess.Close()
	res, err := s.cfg.Provider.Speedtest(r.Context(), sess, 1500000)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "单节点测速失败："+humanizeTunnelError(err))
		return
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.candSpeedtests[nodeID] = rec
	s.speedMu.Unlock()
	if s.cfg.Pool != nil && res.DownloadMbps > 0 {
		s.cfg.Pool.RecordNodeMeasuredSpeed(r.Context(), nodeID, res.DownloadMbps, time.Now().UTC())
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleSubscriptionInfo(w http.ResponseWriter, r *http.Request) {
	subCfg, ok, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil || !ok {
		writeErr(w, http.StatusInternalServerError, "订阅配置未初始化")
		return
	}
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	baseHost := r.Host
	if subCfg.Domain != "" {
		baseHost = subCfg.Domain
		scheme = "https"
	}
	baseURL := fmt.Sprintf("%s://%s/sub/%s", scheme, baseHost, subCfg.Token)

	slots, _ := s.cfg.Store.ListV2InboundSlots(r.Context())
	var snap router.RouterSnapshot
	if s.cfg.Router != nil {
		snap = s.cfg.Router.Snapshot()
	}
	hasACME := s.cfg.CertMgr != nil && s.cfg.CertMgr.HasACME()
	nodes := subscription.BuildNodeDescriptors(slots, subCfg, snap, hasACME)

	writeJSON(w, http.StatusOK, map[string]any{
		"public_host":   subCfg.PublicHost,
		"domain":        subCfg.Domain,
		"has_acme":      hasACME,
		"cf_enabled":    subCfg.CFEnabled,
		"cf_domain":     subCfg.CFDomain,
		"cf_clean_ip":   subCfg.CFCleanIP,
		"hy2_up_mbps":   subCfg.Hy2UpMbps,
		"hy2_down_mbps": subCfg.Hy2DownMbps,
		"urls": map[string]string{
			"v2ray":        baseURL + "?format=v2ray",
			"clash":        baseURL + "?format=clash",
			"shadowrocket": baseURL + "?format=shadowrocket",
		},
		"node_count": len(nodes),
	})
}

func (s *Server) handleSubscriptionSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicHost  *string `json:"public_host"`
		Domain      *string `json:"domain"`
		RotateToken bool    `json:"rotate_token"`
		CFEnabled   *bool   `json:"cf_enabled"`
		CFDomain    *string `json:"cf_domain"`
		CFCleanIP   *string `json:"cf_clean_ip"`
		Hy2UpMbps   *int    `json:"hy2_up_mbps"`
		Hy2DownMbps *int    `json:"hy2_down_mbps"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取订阅配置失败："+humanizeTunnelError(err))
		return
	}
	if req.PublicHost != nil {
		cur.PublicHost = strings.TrimSpace(*req.PublicHost)
	}
	if req.Domain != nil {
		cur.Domain = strings.TrimSpace(strings.ToLower(*req.Domain))
	}
	if req.CFEnabled != nil {
		cur.CFEnabled = *req.CFEnabled
	}
	if req.CFDomain != nil {
		cur.CFDomain = strings.TrimSpace(strings.ToLower(*req.CFDomain))
	}
	if req.CFCleanIP != nil {
		cur.CFCleanIP = strings.TrimSpace(*req.CFCleanIP)
	}
	prevUp := cur.Hy2UpMbps
	if prevUp <= 0 {
		prevUp = 100
	}
	prevDown := cur.Hy2DownMbps
	if prevDown <= 0 {
		prevDown = 100
	}
	hy2Changed := false
	if req.Hy2UpMbps != nil {
		if *req.Hy2UpMbps < 10 || *req.Hy2UpMbps > 1000 {
			writeErr(w, http.StatusBadRequest, "Hysteria2 上行目标带宽需在 10～1000 Mbps 之间")
			return
		}
		if *req.Hy2UpMbps != prevUp {
			hy2Changed = true
		}
		cur.Hy2UpMbps = *req.Hy2UpMbps
	}
	if req.Hy2DownMbps != nil {
		if *req.Hy2DownMbps < 10 || *req.Hy2DownMbps > 1000 {
			writeErr(w, http.StatusBadRequest, "Hysteria2 下行目标带宽需在 10～1000 Mbps 之间")
			return
		}
		if *req.Hy2DownMbps != prevDown {
			hy2Changed = true
		}
		cur.Hy2DownMbps = *req.Hy2DownMbps
	}
	if req.RotateToken || cur.Token == "" {
		tok, err := subscription.GenerateRandomHex(16)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "生成订阅密钥失败")
			return
		}
		cur.Token = tok
	}
	cur.UpdatedAt = time.Now().UTC()
	if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存订阅配置失败："+humanizeTunnelError(err))
		return
	}
	if s.cfg.CertMgr != nil {
		cfDom := ""
		if cur.CFEnabled {
			cfDom = cur.CFDomain
		}
		s.cfg.CertMgr.UpdateDomains(cur.Domain, cfDom)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_host":   cur.PublicHost,
		"domain":        cur.Domain,
		"cf_enabled":    cur.CFEnabled,
		"cf_domain":     cur.CFDomain,
		"cf_clean_ip":   cur.CFCleanIP,
		"hy2_up_mbps":   cur.Hy2UpMbps,
		"hy2_down_mbps": cur.Hy2DownMbps,
	})
	if hy2Changed && s.cfg.Inbound != nil {
		up, down := cur.Hy2UpMbps, cur.Hy2DownMbps
		go func() {
			// Delay reload briefly so the HTTP 200 response completes even if the user
			// is accessing the control panel through an active Hysteria2 proxy slot.
			time.Sleep(250 * time.Millisecond)
			s.cfg.Inbound.UpdateHy2Bandwidth(context.Background(), up, down)
		}()
	}
}

func (s *Server) handleSubscriptionDownload(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	subCfg, ok, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil || !ok || subtle.ConstantTimeCompare([]byte(token), []byte(subCfg.Token)) != 1 {
		http.Error(w, "invalid subscription token", http.StatusForbidden)
		return
	}
	slots, err := s.cfg.Store.ListV2InboundSlots(r.Context())
	if err != nil {
		http.Error(w, "failed to load slots", http.StatusInternalServerError)
		return
	}
	var snap router.RouterSnapshot
	if s.cfg.Router != nil {
		snap = s.cfg.Router.Snapshot()
	}
	hasACME := s.cfg.CertMgr != nil && s.cfg.CertMgr.HasACME()
	nodes := subscription.BuildNodeDescriptors(slots, subCfg, snap, hasACME)
	format := subscription.ParseFormatWithUA(r.URL.Query().Get("format"), r.UserAgent())
	body, ct := subscription.Render(format, nodes)

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Profile-Update-Interval", "6")
	profileTitle := "Aimili 网关"
	if dom := strings.TrimSpace(subCfg.Domain); dom != "" {
		if label := strings.Split(dom, ".")[0]; label != "" {
			profileTitle = "Aimili · " + label
		}
	}
	w.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte(profileTitle)))
	if s.hostTraffic != nil {
		if userinfo := FormatSubscriptionUserinfo(s.hostTraffic.Snapshot(r.Context()), time.Now().UTC()); userinfo != "" {
			w.Header().Set("Subscription-Userinfo", userinfo)
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (s *Server) resolveCandidate(ctx context.Context, nodeID, country string) (tunnel.CandidateNode, error) {
	if s.cfg.Pool == nil {
		return tunnel.CandidateNode{}, errors.New("candidate pool unavailable")
	}
	if nodeID != "" {
		for _, c := range s.cfg.Pool.Candidates() {
			if c.NodeID == nodeID {
				return c.ToTunnelCandidate(), nil
			}
		}
		return tunnel.CandidateNode{}, fmt.Errorf("node %s not found", nodeID)
	}
	var exclude map[string]bool
	if s.cfg.Router != nil {
		exclude = s.cfg.Router.UsedNodeIDs()
	}
	return s.cfg.Pool.PickCandidate(ctx, country, exclude)
}

// EnsureInboundSlots guarantees persistent slot identities exist for slot-1..slot-N without rotating existing keys.
func EnsureInboundSlots(ctx context.Context, st *store.Store, count int) error {
	if st == nil {
		return nil
	}
	existing, err := st.ListV2InboundSlots(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]store.V2InboundSlot, len(existing))
	for _, sl := range existing {
		byID[sl.SlotID] = sl
	}
	now := time.Now().UTC()
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("slot-%d", i)
		if sl, ok := byID[id]; ok {
			if !sl.Enabled {
				sl.Enabled = true
				sl.UpdatedAt = now
				if err := st.UpsertV2InboundSlot(ctx, sl); err != nil {
					return err
				}
			}
			continue
		}
		uuid, err := subscription.GenerateUUIDv4()
		if err != nil {
			return err
		}
		priv, pub, err := subscription.GenerateRealityKeypair()
		if err != nil {
			return err
		}
		sid, err := subscription.GenerateRandomHex(4)
		if err != nil {
			return err
		}
		hy2Pass, err := subscription.GenerateRandomHex(12)
		if err != nil {
			return err
		}
		if err := st.UpsertV2InboundSlot(ctx, store.V2InboundSlot{
			SlotID:            id,
			Protocol:          "vless_reality",
			PublicPort:        basePublicPort + i,
			SocksPort:         baseSocksPort + i,
			UUID:              uuid,
			Hy2Password:       hy2Pass,
			RealityPrivateKey: priv,
			RealityPublicKey:  pub,
			RealityShortID:    sid,
			RealitySNI:        "www.microsoft.com",
			Enabled:           true,
			UpdatedAt:         now,
		}); err != nil {
			return err
		}
	}
	// Disable excess slots when shrinking without deleting their identity keys.
	for _, sl := range existing {
		var idx int
		if _, err := fmt.Sscanf(sl.SlotID, "slot-%d", &idx); err == nil && idx > count && sl.Enabled {
			sl.Enabled = false
			sl.UpdatedAt = now
			if err := st.UpsertV2InboundSlot(ctx, sl); err != nil {
				return err
			}
		}
	}
	return nil
}

// EnsureSubscriptionConfig creates a persistent subscription token and default SOCKS5 creds on first boot.
func EnsureSubscriptionConfig(ctx context.Context, st *store.Store, domain, publicHost string) (store.V2SubscriptionConfig, error) {
	cfg, ok, err := st.GetV2SubscriptionConfig(ctx)
	if err != nil {
		return store.V2SubscriptionConfig{}, err
	}
	if ok && cfg.Token != "" {
		changed := false
		if domain != "" && cfg.Domain == "" {
			cfg.Domain = domain
			changed = true
		}
		if publicHost != "" && cfg.PublicHost == "" {
			cfg.PublicHost = publicHost
			changed = true
		}
		if changed {
			cfg.UpdatedAt = time.Now().UTC()
			_ = st.SaveV2SubscriptionConfig(ctx, cfg)
		}
		return cfg, nil
	}
	tok, err := subscription.GenerateRandomHex(16)
	if err != nil {
		return store.V2SubscriptionConfig{}, err
	}
	pass, err := subscription.GenerateRandomHex(10)
	if err != nil {
		return store.V2SubscriptionConfig{}, err
	}
	cfg = store.V2SubscriptionConfig{
		Token:      tok,
		PublicHost: publicHost,
		Domain:     domain,
		SocksUser:  "aimili",
		SocksPass:  pass,
		UpdatedAt:  time.Now().UTC(),
	}
	if err := st.SaveV2SubscriptionConfig(ctx, cfg); err != nil {
		return store.V2SubscriptionConfig{}, err
	}
	return cfg, nil
}
