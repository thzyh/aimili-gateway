package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thzyh/aimili-gateway/internal/auth"
	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/pool"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/tlsutil"
)

func TestV2APILoginOverviewSSESubscriptionAndStandbyMode(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "v2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hash, err := auth.HashPassword([]byte("s3cr3t-pass"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateAdmin(ctx, store.Admin{
		Username:          "admin",
		PasswordHash:      []byte(hash),
		CreatedAt:         now,
		SecurityUpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	if err := EnsureInboundSlots(ctx, st, 4); err != nil {
		t.Fatal(err)
	}
	subCfg, err := EnsureSubscriptionConfig(ctx, st, "", "203.0.113.42")
	if err != nil {
		t.Fatal(err)
	}

	cm, err := tlsutil.NewCertManager(dir, "", "203.0.113.42")
	if err != nil {
		t.Fatal(err)
	}

	sr := router.NewSlotRouter(nil, router.Options{DefaultSlotCount: 4})
	defer sr.Close()

	pm := pool.NewManager(pool.ManagerOptions{Store: st})

	srv := NewServer(ServerConfig{
		Store:       st,
		Router:      sr,
		Pool:        pm,
		CertMgr:     cm,
		SSEInterval: 50 * time.Millisecond,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1) /healthz is public
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// 2) /api/v2/overview rejects unauthenticated requests
	resp, err = http.Get(ts.URL + "/api/v2/overview")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 before login, got %v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// 3) Login acquires session cookie
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "s3cr3t-pass"})
	resp, err = http.Post(ts.URL+"/api/v2/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: status=%d err=%v", resp.StatusCode, err)
	}
	cookies := resp.Cookies()
	_ = resp.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}

	authReq := func(method, path string, body any) *http.Response {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return res
	}

	// 4) Overview returns 4 active slots + 4 persisted inbound specs
	res := authReq(http.MethodGet, "/api/v2/overview", nil)
	var ov OverviewPayload
	_ = json.NewDecoder(res.Body).Decode(&ov)
	_ = res.Body.Close()
	if ov.Router.ActiveSlotCount != 4 || len(ov.InboundBySlot) != 4 {
		t.Fatalf("expected 4 slots & 4 inbounds, got slots=%d inbounds=%d", ov.Router.ActiveSlotCount, len(ov.InboundBySlot))
	}

	// 5) SSE stream immediately delivers an overview event frame
	sseCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v2/events", nil)
	for _, c := range cookies {
		sseReq.AddCookie(c)
	}
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseRes.StatusCode != http.StatusOK {
		t.Fatalf("SSE failed: %v", err)
	}
	sc := bufio.NewScanner(sseRes.Body)
	var sawEvent, sawData bool
	for sc.Scan() {
		line := sc.Text()
		if line == "event: overview" {
			sawEvent = true
		}
		if strings.HasPrefix(line, "data: {") {
			sawData = true
			break
		}
	}
	_ = sseRes.Body.Close()
	if !sawEvent || !sawData {
		t.Fatalf("expected SSE overview event frame, sawEvent=%v sawData=%v", sawEvent, sawData)
	}

	// 6) Update standby mode + pool capacity (100) and verify immediate live + overview + persistence effect
	res = authReq(http.MethodPost, "/api/v2/standby/mode", map[string]any{
		"standby_mode":        "dedicated",
		"slot_count":          4,
		"shared_standby_size": 2,
		"pool_capacity":       100,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("standby mode update failed: %d", res.StatusCode)
	}
	var modeResp map[string]any
	_ = json.NewDecoder(res.Body).Decode(&modeResp)
	_ = res.Body.Close()
	if gotCap, _ := modeResp["pool_capacity"].(float64); int(gotCap) != 100 {
		t.Fatalf("expected pool_capacity=100 in response, got %+v", modeResp)
	}
	if pm.Capacity() != 100 {
		t.Fatalf("expected live pool manager capacity=100, got %d", pm.Capacity())
	}
	if rcfg, err := st.GetV2RouterSettings(ctx); err != nil || rcfg.PoolCapacity != 100 {
		t.Fatalf("expected persisted pool_capacity=100, got %+v err=%v", rcfg, err)
	}
	ovRes2 := authReq(http.MethodGet, "/api/v2/overview", nil)
	var ov2 OverviewPayload
	_ = json.NewDecoder(ovRes2.Body).Decode(&ov2)
	_ = ovRes2.Body.Close()
	if ov2.CandidateStats.Capacity != 100 {
		t.Fatalf("expected overview candidate_stats.capacity=100, got %d", ov2.CandidateStats.Capacity)
	}

	// Numeric bounds validation rejects out-of-range values with 400
	badCap := authReq(http.MethodPost, "/api/v2/standby/mode", map[string]any{"pool_capacity": 500})
	if badCap.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range pool_capacity, got %d", badCap.StatusCode)
	}
	_ = badCap.Body.Close()
	badShared := authReq(http.MethodPost, "/api/v2/standby/mode", map[string]any{"shared_standby_size": 9})
	if badShared.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range shared_standby_size, got %d", badShared.StatusCode)
	}
	_ = badShared.Body.Close()
	badHy2 := authReq(http.MethodPut, "/api/v2/subscriptions/settings", map[string]any{"hy2_up_mbps": 5})
	if badHy2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range hy2_up_mbps, got %d", badHy2.StatusCode)
	}
	_ = badHy2.Body.Close()

	res = authReq(http.MethodPost, "/api/v2/slots/slot-1/protocol", map[string]string{"protocol": "hysteria2"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("protocol switch failed: %d", res.StatusCode)
	}
	_ = res.Body.Close()

	// 7) Public /sub/{token} serves Clash YAML & rejects wrong token
	badSub, _ := http.Get(ts.URL + "/sub/wrong-token?format=clash")
	if badSub.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid sub token, got %d", badSub.StatusCode)
	}
	_ = badSub.Body.Close()

	goodSub, err := http.Get(ts.URL + "/sub/" + subCfg.Token + "?format=clash")
	if err != nil || goodSub.StatusCode != http.StatusOK {
		t.Fatalf("valid sub failed: %v", err)
	}
	if !strings.HasPrefix(goodSub.Header.Get("Profile-Title"), "base64:") {
		t.Fatalf("expected Profile-Title header, got %q", goodSub.Header.Get("Profile-Title"))
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(goodSub.Body)
	_ = goodSub.Body.Close()
	if !strings.Contains(buf.String(), "type: hysteria2") || !strings.Contains(buf.String(), "type: vless") {
		t.Fatalf("expected switched hysteria2 + vless in clash yaml:\n%s", buf.String())
	}

	// UA auto-detection when ?format= is omitted (Clash Verge UA -> Clash YAML)
	uaReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/sub/"+subCfg.Token, nil)
	uaReq.Header.Set("User-Agent", "clash-verge/v2.2.3")
	uaRes, err := http.DefaultClient.Do(uaReq)
	if err != nil || uaRes.StatusCode != http.StatusOK {
		t.Fatalf("UA auto-detect sub failed: %v", err)
	}
	if !strings.HasPrefix(uaRes.Header.Get("Content-Type"), "text/yaml") {
		t.Fatalf("expected text/yaml for clash-verge UA without ?format=, got %q", uaRes.Header.Get("Content-Type"))
	}
	_ = uaRes.Body.Close()

	// 8) Active login devices management: second login from mobile UA, list, revoke single & revoke others
	login2Req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v2/auth/login", bytes.NewReader(loginBody))
	login2Req.Header.Set("Content-Type", "application/json")
	login2Req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Safari/604.1")
	login2Res, err := http.DefaultClient.Do(login2Req)
	if err != nil || login2Res.StatusCode != http.StatusOK {
		t.Fatalf("second login failed: status=%d err=%v", login2Res.StatusCode, err)
	}
	cookies2 := login2Res.Cookies()
	_ = login2Res.Body.Close()

	sessRes := authReq(http.MethodGet, "/api/v2/auth/sessions", nil)
	if sessRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v2/auth/sessions failed: %d", sessRes.StatusCode)
	}
	var sessPayload struct {
		CurrentSessionID int64               `json:"current_session_id"`
		Sessions         []activeSessionView `json:"sessions"`
	}
	_ = json.NewDecoder(sessRes.Body).Decode(&sessPayload)
	_ = sessRes.Body.Close()
	if len(sessPayload.Sessions) != 2 || sessPayload.CurrentSessionID <= 0 {
		t.Fatalf("expected 2 active sessions, got %+v", sessPayload)
	}

	var otherID int64
	for _, s := range sessPayload.Sessions {
		if !s.IsCurrent {
			otherID = s.ID
			if !strings.Contains(s.DeviceLabel, "iPhone") {
				t.Fatalf("expected iPhone device label, got %q", s.DeviceLabel)
			}
		}
	}
	if otherID == 0 {
		t.Fatalf("expected non-current session ID in list: %+v", sessPayload.Sessions)
	}

	// Cannot revoke current session via DELETE /api/v2/auth/sessions/{id}
	selfDel := authReq(http.MethodDelete, "/api/v2/auth/sessions/"+strconv.FormatInt(sessPayload.CurrentSessionID, 10), nil)
	if selfDel.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when revoking current session, got %d", selfDel.StatusCode)
	}
	_ = selfDel.Body.Close()

	// Revoke other device and confirm its cookie is immediately rejected with 401
	otherDel := authReq(http.MethodDelete, "/api/v2/auth/sessions/"+strconv.FormatInt(otherID, 10), nil)
	if otherDel.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 revoking other session, got %d", otherDel.StatusCode)
	}
	_ = otherDel.Body.Close()

	probeOtherReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v2/auth/me", nil)
	for _, c := range cookies2 {
		probeOtherReq.AddCookie(c)
	}
	probeOtherRes, err := http.DefaultClient.Do(probeOtherReq)
	if err != nil || probeOtherRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked device to receive 401, got status=%d err=%v", probeOtherRes.StatusCode, err)
	}
	_ = probeOtherRes.Body.Close()

	// 9) WAL-consistent SQLite backup endpoint returns a valid SQLite header
	bkpRes := authReq(http.MethodGet, "/api/v2/system/backup", nil)
	if bkpRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v2/system/backup failed: %d", bkpRes.StatusCode)
	}
	var bkpBuf bytes.Buffer
	_, _ = bkpBuf.ReadFrom(bkpRes.Body)
	_ = bkpRes.Body.Close()
	if bkpBuf.Len() < 4096 || !bytes.HasPrefix(bkpBuf.Bytes(), []byte("SQLite format 3\x00")) {
		t.Fatalf("expected valid SQLite backup file, got %d bytes prefix=%q", bkpBuf.Len(), bkpBuf.String()[:min(16, bkpBuf.Len())])
	}
}
