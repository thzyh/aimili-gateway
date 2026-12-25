package api

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	loginFailWindow   = 5 * time.Minute
	loginFailLimit    = 8
	loginLockDuration = 15 * time.Minute
	loginTrackMaxIPs  = 256
	defaultMaxBody    = 1 << 20 // 1 MiB for standard API JSON payloads
)

var trustedCFNets = func() []*net.IPNet {
	out := make([]*net.IPNet, 0, len(defaultCloudflareIPv4CIDRs))
	for _, raw := range defaultCloudflareIPv4CIDRs {
		if _, n, err := net.ParseCIDR(raw); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

type loginFailRecord struct {
	count       int
	windowStart time.Time
	lockedUntil time.Time
}

type loginGuard struct {
	mu       sync.Mutex
	records  map[string]*loginFailRecord
	argonSem chan struct{}
	nowFn    func() time.Time
}

func newLoginGuard() *loginGuard {
	return &loginGuard{
		records:  make(map[string]*loginFailRecord),
		argonSem: make(chan struct{}, 1), // Strictly serialize 64 MiB Argon2id checks on 512 MiB VPS
		nowFn:    func() time.Time { return time.Now().UTC() },
	}
}

func (g *loginGuard) checkAllowed(ip string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.nowFn()
	rec, ok := g.records[ip]
	if !ok {
		return true, 0
	}
	if !rec.lockedUntil.IsZero() && now.Before(rec.lockedUntil) {
		return false, rec.lockedUntil.Sub(now)
	}
	if !rec.lockedUntil.IsZero() && !now.Before(rec.lockedUntil) {
		delete(g.records, ip)
	}
	return true, 0
}

func (g *loginGuard) recordFailure(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.nowFn()
	if len(g.records) >= loginTrackMaxIPs {
		for k, v := range g.records {
			if now.Sub(v.windowStart) > loginFailWindow && (v.lockedUntil.IsZero() || now.After(v.lockedUntil)) {
				delete(g.records, k)
			}
		}
		if len(g.records) >= loginTrackMaxIPs {
			g.records = make(map[string]*loginFailRecord)
		}
	}
	rec, ok := g.records[ip]
	if !ok || now.Sub(rec.windowStart) > loginFailWindow {
		rec = &loginFailRecord{count: 1, windowStart: now}
		g.records[ip] = rec
		return
	}
	rec.count++
	if rec.count >= loginFailLimit {
		rec.lockedUntil = now.Add(loginLockDuration)
	}
}

func (g *loginGuard) recordSuccess(ip string) {
	g.mu.Lock()
	delete(g.records, ip)
	g.mu.Unlock()
}

func normalizeRequestHost(rawHost string) string {
	h := strings.TrimSpace(strings.ToLower(rawHost))
	if h == "" {
		return ""
	}
	if parsed, _, err := net.SplitHostPort(h); err == nil {
		h = parsed
	}
	return strings.Trim(h, "[]")
}

func remotePeerIP(r *http.Request) net.IP {
	if r == nil {
		return nil
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return net.ParseIP(addr.Unmap().String())
	}
	return net.ParseIP(host)
}

func isTrustedProxyPeer(r *http.Request) bool {
	ip := remotePeerIP(r)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	return isOfficialCloudflareIP(ip, trustedCFNets)
}

// isRequestHostAllowed enforces domain-only access once a control-panel domain is configured:
// - loopback peer (127.0.0.1 / ::1) -> allowed (local healthz & ops scripts)
// - Host == configured Domain -> allowed for full panel, API, and subscriptions
// - Host == configured CFDomain -> allowed ONLY for /ws/{id} WebSocket proxy (never exposes panel UI/API)
// - any bare public IP or unknown host -> rejected with 404
func (s *Server) isRequestHostAllowed(r *http.Request) bool {
	if s.cfg.CertMgr == nil {
		return true
	}
	dom := strings.ToLower(strings.TrimSpace(s.cfg.CertMgr.Domain()))
	if dom == "" {
		return true
	}
	if ip := remotePeerIP(r); ip != nil && ip.IsLoopback() {
		return true
	}
	reqHost := normalizeRequestHost(r.Host)
	if reqHost == dom {
		return true
	}
	cfDom := strings.ToLower(strings.TrimSpace(s.cfg.CertMgr.CFDomain()))
	if cfDom != "" && reqHost == cfDom && strings.HasPrefix(r.URL.Path, "/ws/") {
		return true
	}
	return false
}

func applySecurityHeaders(w http.ResponseWriter, hasACME bool) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	if hasACME {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// verifySameOrigin guards cookie-authenticated state-changing endpoints against cross-site CSRF.
func verifySameOrigin(r *http.Request) error {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs == "cross-site" {
		return fmt.Errorf("已拦截跨站请求（CSRF 防护）")
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil {
			return fmt.Errorf("请求来源格式无效")
		}
		originHost := normalizeRequestHost(u.Host)
		reqHost := normalizeRequestHost(r.Host)
		if originHost == "" || reqHost == "" || originHost != reqHost {
			return fmt.Errorf("请求来源域名与当前控制台不一致，已拦截")
		}
	}
	return nil
}
