package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/auth"
	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
)

func TestHostIsolationBlocksBareIPAndRestrictsCFDomainToWS(t *testing.T) {
	cm, err := tlsutil.NewCertManager(t.TempDir(), "gw.example.com", "203.0.113.10")
	if err != nil {
		t.Fatal(err)
	}
	cm.UpdateDomains("gw.example.com", "cdn.example.com")

	srv := NewServer(ServerConfig{
		CertMgr: cm,
		StaticUI: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("PANEL_UI"))
		}),
	})

	// 1. Bare public IP accessing panel or /healthz -> 404 blocked!
	for _, path := range []string{"/", "/healthz", "/api/v2/auth/me"} {
		req := httptest.NewRequest(http.MethodGet, "https://203.0.113.10"+path, nil)
		req.Host = "203.0.113.10"
		req.RemoteAddr = "198.51.100.55:44321"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bare IP %s expected 404, got %d", path, rec.Code)
		}
	}

	// 2. Configured panel domain -> 200 OK with security headers!
	reqDom := httptest.NewRequest(http.MethodGet, "https://gw.example.com/", nil)
	reqDom.Host = "gw.example.com"
	reqDom.RemoteAddr = "198.51.100.55:44321"
	recDom := httptest.NewRecorder()
	srv.ServeHTTP(recDom, reqDom)
	if recDom.Code != http.StatusOK || !strings.Contains(recDom.Body.String(), "PANEL_UI") {
		t.Fatalf("configured domain expected 200 PANEL_UI, got %d %q", recDom.Code, recDom.Body.String())
	}
	if recDom.Header().Get("X-Frame-Options") != "DENY" ||
		recDom.Header().Get("Referrer-Policy") != "no-referrer" ||
		recDom.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", recDom.Header())
	}

	// 3. Cloudflare CDN domain -> blocks panel UI (404), allows /ws/ route to reach handler!
	reqCFUI := httptest.NewRequest(http.MethodGet, "https://cdn.example.com/", nil)
	reqCFUI.Host = "cdn.example.com"
	reqCFUI.RemoteAddr = "104.18.1.2:44321"
	recCFUI := httptest.NewRecorder()
	srv.ServeHTTP(recCFUI, reqCFUI)
	if recCFUI.Code != http.StatusNotFound {
		t.Fatalf("CF domain root UI expected 404, got %d", recCFUI.Code)
	}

	reqCFWS := httptest.NewRequest(http.MethodGet, "https://cdn.example.com/ws/slot-1", nil)
	reqCFWS.Host = "cdn.example.com"
	reqCFWS.RemoteAddr = "104.18.1.2:44321"
	recCFWS := httptest.NewRecorder()
	srv.ServeHTTP(recCFWS, reqCFWS)
	// Inbound is nil in unit test so reaching handleWSProxy returns 503 (NOT 404).
	if recCFWS.Code != http.StatusServiceUnavailable {
		t.Fatalf("CF domain /ws/slot-1 should pass host guard and reach WS handler (503), got %d", recCFWS.Code)
	}

	// 4. Local loopback probe -> always allowed for /healthz!
	reqLo := httptest.NewRequest(http.MethodGet, "https://127.0.0.1/healthz", nil)
	reqLo.Host = "127.0.0.1"
	reqLo.RemoteAddr = "127.0.0.1:54321"
	recLo := httptest.NewRecorder()
	srv.ServeHTTP(recLo, reqLo)
	if recLo.Code != http.StatusOK {
		t.Fatalf("loopback /healthz expected 200, got %d", recLo.Code)
	}
}

func TestLoginRateLimitSpoofProofIPAndCSRFGuard(t *testing.T) {
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "sec.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hash, err := auth.HashPassword([]byte("CorrectPass123!"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateAdmin(context.Background(), store.Admin{
		Username:          "admin",
		PasswordHash:      []byte(hash),
		CreatedAt:         now,
		SecurityUpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerConfig{Store: st})

	// 1. Cross-site POST must be blocked with 403 by CSRF guard.
	csrfReq := httptest.NewRequest(http.MethodPost, "https://gw.example.com/api/v2/auth/login", strings.NewReader(`{"username":"admin","password":"x"}`))
	csrfReq.Host = "gw.example.com"
	csrfReq.Header.Set("Origin", "https://evil.attacker.test")
	csrfRec := httptest.NewRecorder()
	srv.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("expected cross-origin POST to be blocked with 403, got %d", csrfRec.Code)
	}

	// 2. Spoofing X-Forwarded-For from a public non-CF peer must NOT bypass rate limiting.
	for i := 0; i < loginFailLimit; i++ {
		req := httptest.NewRequest(http.MethodPost, "https://gw.example.com/api/v2/auth/login", strings.NewReader(`{"username":"wrong","password":"x"}`))
		req.Host = "gw.example.com"
		req.RemoteAddr = "198.51.100.77:50000"
		req.Header.Set("X-Forwarded-For", "1.2.3."+string(rune('1'+i)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, rec.Code)
		}
	}
	// Next attempt from same real IP (even with a different spoofed header) must return 429!
	lockedReq := httptest.NewRequest(http.MethodPost, "https://gw.example.com/api/v2/auth/login", strings.NewReader(`{"username":"admin","password":"CorrectPass123!"}`))
	lockedReq.Host = "gw.example.com"
	lockedReq.RemoteAddr = "198.51.100.77:50001"
	lockedReq.Header.Set("CF-Connecting-IP", "8.8.8.8")
	lockedRec := httptest.NewRecorder()
	srv.ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after %d failures despite spoofed headers, got %d: %s", loginFailLimit, lockedRec.Code, lockedRec.Body.String())
	}
}
