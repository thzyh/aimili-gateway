package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/thzyh/aimili-gateway/internal/auth"
	"github.com/thzyh/aimili-gateway/internal/store"
	"github.com/thzyh/aimili-gateway/internal/v2/inbound"
	"github.com/thzyh/aimili-gateway/internal/v2/pool"
	"github.com/thzyh/aimili-gateway/internal/v2/router"
	"github.com/thzyh/aimili-gateway/internal/v2/subscription"
	"github.com/thzyh/aimili-gateway/internal/v2/tunnel"
)

func buildSpeedtestRecord(res tunnel.SpeedtestResult) SpeedtestRecord {
	ttfbMs := res.TTFB.Milliseconds()
	if ttfbMs <= 0 {
		ttfbMs = 1
	}
	diag := "可用"
	switch {
	case res.DownloadMbps >= 10 && ttfbMs <= 350:
		diag = "极速"
	case res.DownloadMbps >= 3 && ttfbMs <= 600:
		diag = "流畅"
	case res.DownloadMbps >= 1:
		diag = "一般"
	default:
		diag = "偏慢"
	}
	return SpeedtestRecord{
		SpeedtestResult: res,
		TTFBMs:          ttfbMs,
		Diagnosis:       diag,
	}
}

func (s *Server) runSlotSpeedtest(ctx context.Context, slotID string) (SpeedtestRecord, error) {
	res, err := s.cfg.Router.SpeedtestSlot(ctx, slotID)
	if err != nil {
		return SpeedtestRecord{}, fmt.Errorf("现役出口测速失败：%s", humanizeTunnelError(err))
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.slotSpeedtests[slotID] = rec
	s.speedMu.Unlock()
	if s.cfg.Pool != nil && res.DownloadMbps > 0 {
		for _, sl := range s.cfg.Router.Snapshot().Slots {
			if sl.SlotID == slotID && sl.Active != nil && sl.Active.NodeID != "" {
				s.cfg.Pool.RecordNodeMeasuredSpeed(ctx, sl.Active.NodeID, res.DownloadMbps, time.Now().UTC())
				break
			}
		}
	}
	return rec, nil
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "存储未初始化")
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if len(strings.TrimSpace(req.NewPassword)) < 8 {
		writeErr(w, http.StatusBadRequest, "新密码长度不能少于 8 位")
		return
	}
	admin, err := s.cfg.Store.GetAdmin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取管理员账户")
		return
	}
	// Serialize Argon2id password verification & hashing with loginGuard to prevent 512 MiB OOM spikes.
	select {
	case s.loginGuard.argonSem <- struct{}{}:
		defer func() { <-s.loginGuard.argonSem }()
	case <-r.Context().Done():
		writeErr(w, http.StatusRequestTimeout, "密码校验超时，请重试")
		return
	}
	ok, err := auth.VerifyPassword(string(admin.PasswordHash), []byte(req.CurrentPassword))
	if err != nil || !ok {
		go func() {
			runtime.GC()
			debug.FreeOSMemory()
		}()
		writeErr(w, http.StatusUnauthorized, "当前密码不正确")
		return
	}
	newHash, err := auth.HashPassword([]byte(req.NewPassword))
	go func() {
		runtime.GC()
		debug.FreeOSMemory()
	}()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "密码加密失败")
		return
	}
	now := time.Now().UTC()
	if err := s.cfg.Store.UpdateAdminSecurityAndRevokeSessions(r.Context(), store.AdminSecurityUpdate{
		ExpectedSecurityUpdatedAt: admin.SecurityUpdatedAt,
		Username:                  admin.Username,
		PasswordHash:              []byte(newHash),
		TOTPEnabled:               admin.TOTPEnabled,
		TOTPSecretCiphertext:      admin.TOTPSecretCiphertext,
		Action:                    "change_password",
		UpdatedAt:                 now,
	}); err != nil {
		writeErr(w, http.StatusConflict, "密码更新冲突，请重试")
		return
	}
	if strings.TrimSpace(s.cfg.DataDir) != "" {
		_ = os.Remove(filepath.Join(s.cfg.DataDir, "initial-admin.txt"))
	}

	// Re-issue a fresh session cookie so the current browser tab stays signed in smoothly.
	rawToken := make([]byte, 32)
	rawCSRF := make([]byte, 32)
	_, _ = rand.Read(rawToken)
	_, _ = rand.Read(rawCSRF)
	tokenStr := base64.RawURLEncoding.EncodeToString(rawToken)
	csrfStr := base64.RawURLEncoding.EncodeToString(rawCSRF)
	_ = s.cfg.Store.CreateSession(r.Context(), store.Session{
		TokenHash:     sha256.Sum256([]byte(tokenStr)),
		CSRFTokenHash: sha256.Sum256([]byte(csrfStr)),
		ClientIP:      extractClientIP(r),
		UserAgent:     sanitizeUserAgent(r.UserAgent()),
		CreatedAt:     now,
		LastActiveAt:  now,
		ExpiresAt:     now.Add(sessionTTL),
	})
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tokenStr,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SecureCook,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func sanitizeUserAgent(raw string) string {
	ua := strings.TrimSpace(raw)
	if len(ua) > 256 {
		ua = ua[:256]
	}
	return ua
}

func describeSessionDevice(ua string) string {
	s := strings.ToLower(strings.TrimSpace(ua))
	if s == "" {
		return "未知浏览器 / 设备"
	}
	osName := "其他系统"
	switch {
	case strings.Contains(s, "iphone"):
		osName = "iPhone"
	case strings.Contains(s, "ipad"):
		osName = "iPad"
	case strings.Contains(s, "android"):
		osName = "Android"
	case strings.Contains(s, "windows"):
		osName = "Windows"
	case strings.Contains(s, "macintosh") || strings.Contains(s, "mac os x"):
		osName = "macOS"
	case strings.Contains(s, "linux"):
		osName = "Linux"
	}

	browser := "浏览器"
	switch {
	case strings.Contains(s, "edg/"):
		browser = "Edge"
	case strings.Contains(s, "opr/") || strings.Contains(s, "opera"):
		browser = "Opera"
	case strings.Contains(s, "firefox/"):
		browser = "Firefox"
	case strings.Contains(s, "chrome/") || strings.Contains(s, "crios/"):
		browser = "Chrome"
	case strings.Contains(s, "safari/"):
		browser = "Safari"
	case strings.Contains(s, "curl/"):
		browser = "curl"
	case strings.Contains(s, "python"):
		browser = "Python 客户端"
	}
	return osName + " · " + browser
}

type activeSessionView struct {
	ID           int64  `json:"id"`
	IsCurrent    bool   `json:"is_current"`
	DeviceLabel  string `json:"device_label"`
	ClientIP     string `json:"client_ip"`
	UserAgent    string `json:"user_agent,omitempty"`
	CreatedAt    string `json:"created_at"`
	LastActiveAt string `json:"last_active_at"`
	ExpiresAt    string `json:"expires_at"`
}

func (s *Server) currentRequestSession(r *http.Request) (store.Session, bool) {
	if s.cfg.Store == nil {
		return store.Session{}, false
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return store.Session{}, false
	}
	sess, err := s.cfg.Store.GetSession(r.Context(), sha256.Sum256([]byte(cookie.Value)), time.Now().UTC())
	if err != nil {
		return store.Session{}, false
	}
	return sess, true
}

func (s *Server) handleSessionsList(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"current_session_id": 0,
			"sessions":           []activeSessionView{},
		})
		return
	}
	curSess, hasCur := s.currentRequestSession(r)
	list, err := s.cfg.Store.ListActiveSessions(r.Context(), time.Now().UTC())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "查询活跃登录设备失败")
		return
	}
	out := make([]activeSessionView, 0, len(list))
	for _, sess := range list {
		out = append(out, activeSessionView{
			ID:           sess.ID,
			IsCurrent:    hasCur && sess.ID == curSess.ID,
			DeviceLabel:  describeSessionDevice(sess.UserAgent),
			ClientIP:     sess.ClientIP,
			UserAgent:    sess.UserAgent,
			CreatedAt:    sess.CreatedAt.UTC().Format(time.RFC3339),
			LastActiveAt: sess.LastActiveAt.UTC().Format(time.RFC3339),
			ExpiresAt:    sess.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	var curID int64
	if hasCur {
		curID = curSess.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current_session_id": curID,
		"sessions":           out,
	})
}

func (s *Server) handleSessionRevoke(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "存储未初始化")
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "会话 ID 无效")
		return
	}
	curSess, hasCur := s.currentRequestSession(r)
	if hasCur && curSess.ID == id {
		writeErr(w, http.StatusBadRequest, "不可强制下线当前正在使用的设备，如需退出请点击右上角退出登录")
		return
	}
	if err := s.cfg.Store.RevokeSessionByID(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "该登录会话不存在或已下线")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "revoked_id": id})
}

func (s *Server) handleSessionsRevokeOthers(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "存储未初始化")
		return
	}
	curSess, hasCur := s.currentRequestSession(r)
	if !hasCur {
		writeErr(w, http.StatusUnauthorized, "无法识别当前设备会话")
		return
	}
	n, err := s.cfg.Store.RevokeOtherSessions(r.Context(), curSess.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "下线其他设备失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "revoked": n})
}

func (s *Server) handleSlotCheck(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.CheckSlot(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "连通性检测失败："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSlotForceRefresh(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.ForceRefreshSlot(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "主动防老化刷新失败："+humanizeTunnelError(err))
		return
	}
	s.clearSlotSpeedtest(slotID)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSlotCountry(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	var req struct {
		Country string `json:"country"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	country := strings.ToUpper(strings.TrimSpace(req.Country))
	if err := s.cfg.Router.SetSlotDesiredCountry(slotID, country); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if s.cfg.Store != nil {
		_ = s.cfg.Store.UpdateV2SlotDesiredCountry(r.Context(), slotID, country)
	}
	if country != "" && s.cfg.Pool != nil && s.cfg.Pool.AvailableCount(country) < 3 {
		go func(cc string) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			_, _, _ = s.cfg.Pool.RefreshCountry(bgCtx, cc)
		}(country)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"slot_id":         slotID,
		"desired_country": country,
	})
}

func (s *Server) handleSlotSpeedtestAll(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Router.Snapshot()
	results := make(map[string]SpeedtestRecord)
	errs := make(map[string]string)
	for _, sl := range snap.Slots {
		if sl.Active == nil {
			errs[sl.SlotID] = "离线"
			continue
		}
		if r.Context().Err() != nil {
			break
		}
		rec, err := s.runSlotSpeedtest(r.Context(), sl.SlotID)
		if err != nil {
			errs[sl.SlotID] = err.Error()
			continue
		}
		results[sl.SlotID] = rec
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"errors":  errs,
	})
}

func (s *Server) handleSlotShare(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	subCfg, ok, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil || !ok {
		writeErr(w, http.StatusInternalServerError, "订阅配置未初始化")
		return
	}
	slots, err := s.cfg.Store.ListV2InboundSlots(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var snap router.RouterSnapshot
	if s.cfg.Router != nil {
		snap = s.cfg.Router.Snapshot()
	}
	hasACME := s.cfg.CertMgr != nil && s.cfg.CertMgr.HasACME()
	nodes := subscription.BuildNodeDescriptors(slots, subCfg, snap, hasACME)
	for _, n := range nodes {
		if n.Slot.SlotID == slotID {
			writeJSON(w, http.StatusOK, map[string]any{
				"slot_id":          slotID,
				"protocol":         n.Slot.Protocol,
				"public_port":      n.Slot.PublicPort,
				"country":          n.Country,
				"uri":              subscription.FormatSingleNodeURI(n, false),
				"shadowrocket_uri": subscription.FormatSingleNodeURI(n, true),
			})
			return
		}
	}
	writeErr(w, http.StatusNotFound, "未找到该出口入站信息")
}

func (s *Server) handleStandbyAssign(w http.ResponseWriter, r *http.Request) {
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
	snap, err := s.cfg.Router.SetDedicatedStandby(r.Context(), slotID, cand)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "设置专属热备失败："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleStandbySpeedtest(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	res, err := s.cfg.Router.SpeedtestDedicatedStandby(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "专属热备测速失败："+humanizeTunnelError(err))
		return
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.standbySpeedtests[slotID] = rec
	s.speedMu.Unlock()
	if s.cfg.Pool != nil && res.DownloadMbps > 0 {
		for _, sl := range s.cfg.Router.Snapshot().Slots {
			if sl.SlotID == slotID && sl.DedicatedStandby != nil && sl.DedicatedStandby.NodeID != "" {
				s.cfg.Pool.RecordNodeMeasuredSpeed(r.Context(), sl.DedicatedStandby.NodeID, res.DownloadMbps, time.Now().UTC())
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleStandbyRetry(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.RetryDedicatedStandby(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "重补专属热备失败："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSharedStandbyReplace(w http.ResponseWriter, r *http.Request) {
	targetNodeID := r.PathValue("id")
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
	snap, err := s.cfg.Router.ReplaceSharedStandby(r.Context(), targetNodeID, cand)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "替换共享热备失败（原热备已保留）："+humanizeTunnelError(err))
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSharedStandbySpeedtest(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	res, err := s.cfg.Router.SpeedtestSharedStandby(r.Context(), nodeID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "共享热备测速失败："+humanizeTunnelError(err))
		return
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.sharedStandbySpeedtests[nodeID] = rec
	s.speedMu.Unlock()
	if s.cfg.Pool != nil && res.DownloadMbps > 0 {
		s.cfg.Pool.RecordNodeMeasuredSpeed(r.Context(), nodeID, res.DownloadMbps, time.Now().UTC())
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleCandidateCountries(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Pool == nil {
		writeJSON(w, http.StatusOK, []pool.CountryAvailability{})
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Pool.CountryStats())
}

type favoriteView struct {
	NodeID    string    `json:"node_id"`
	IP        string    `json:"ip"`
	HostName  string    `json:"host_name"`
	Country   string    `json:"country"`
	Note      string    `json:"note"`
	Online    bool      `json:"online"`
	Score     int       `json:"quality_score"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Server) handleFavoritesList(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Pool == nil {
		writeJSON(w, http.StatusOK, []favoriteView{})
		return
	}
	favs := s.cfg.Pool.ListFavorites()
	cands := s.cfg.Pool.Candidates()
	byID := make(map[string]pool.CandidateEntry, len(cands))
	for _, c := range cands {
		byID[c.NodeID] = c
	}
	out := make([]favoriteView, 0, len(favs))
	for _, f := range favs {
		v := favoriteView{
			NodeID:    f.NodeID,
			IP:        f.IP,
			HostName:  f.HostName,
			Country:   f.Country,
			Note:      f.Note,
			CreatedAt: f.CreatedAt,
		}
		if c, ok := byID[f.NodeID]; ok {
			v.Online = true
			v.Score = c.QualityScore
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleFavoriteNoteUpdate(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	var req struct {
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if err := s.cfg.Pool.UpdateFavoriteNote(r.Context(), nodeID, strings.TrimSpace(req.Note)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"node_id": nodeID, "note": strings.TrimSpace(req.Note)})
}

func (s *Server) handleCooldownClear(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NodeID string `json:"node_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	nodeID := strings.TrimSpace(req.NodeID)
	if err := s.cfg.Pool.ClearCooldown(r.Context(), nodeID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"candidates": s.cfg.Pool.Candidates(),
	})
}

func extractClientIP(r *http.Request) string {
	// Only trust forwarding headers when the direct TCP peer is loopback or an official Cloudflare edge IP;
	// prevents public direct callers from spoofing X-Forwarded-For / CF-Connecting-IP.
	if isTrustedProxyPeer(r) {
		for _, hdr := range []string{"CF-Connecting-IP", "X-Real-IP", "X-Forwarded-For"} {
			if v := strings.TrimSpace(r.Header.Get(hdr)); v != "" {
				first := strings.TrimSpace(strings.Split(v, ",")[0])
				if addr, err := netip.ParseAddr(first); err == nil {
					return addr.Unmap().String()
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		if addr, perr := netip.ParseAddr(host); perr == nil {
			return addr.Unmap().String()
		}
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) effectivePublicHost(subCfg store.V2SubscriptionConfig, r *http.Request) string {
	if strings.TrimSpace(subCfg.Domain) != "" {
		return strings.TrimSpace(subCfg.Domain)
	}
	if strings.TrimSpace(subCfg.PublicHost) != "" {
		return strings.TrimSpace(subCfg.PublicHost)
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err == nil && host != "" {
		return host
	}
	if r.Host != "" {
		return r.Host
	}
	return "127.0.0.1"
}

type socksItem struct {
	SlotID  string `json:"slot_id"`
	Port    int    `json:"port"`
	Country string `json:"country"`
	ExitIP  string `json:"exit_ip"`
	Health  string `json:"health"`
	TTFBMs  int64  `json:"ttfb_ms"`
	URI     string `json:"uri"`
}

func (s *Server) buildSocksItems(ctx context.Context, subCfg store.V2SubscriptionConfig, host string) []socksItem {
	slots, _ := s.cfg.Store.ListV2InboundSlots(ctx)
	var snap router.RouterSnapshot
	if s.cfg.Router != nil {
		snap = s.cfg.Router.Snapshot()
	}
	bySlot := make(map[string]router.SlotSnapshot, len(snap.Slots))
	for _, sl := range snap.Slots {
		bySlot[sl.SlotID] = sl
	}
	items := make([]socksItem, 0, len(slots))
	for _, sl := range slots {
		if !sl.Enabled || sl.SocksPort <= 0 {
			continue
		}
		item := socksItem{
			SlotID: sl.SlotID,
			Port:   sl.SocksPort,
			Health: "offline",
			URI:    subscription.FormatSocks5HURI(host, sl.SocksPort, subCfg.SocksUser, subCfg.SocksPass),
		}
		if ss, ok := bySlot[sl.SlotID]; ok {
			item.Health = string(ss.Health)
			if ss.Active != nil {
				item.Country = ss.Active.Country
				item.ExitIP = ss.Active.ExitIP
				item.TTFBMs = ss.Active.TTFBMs
			}
		}
		items = append(items, item)
	}
	return items
}

func (s *Server) handleSocksPool(w http.ResponseWriter, r *http.Request) {
	subCfg, ok, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil || !ok {
		writeErr(w, http.StatusInternalServerError, "配置未初始化")
		return
	}
	host := s.effectivePublicHost(subCfg, r)
	var blocked int64
	if s.cfg.Inbound != nil {
		blocked = s.cfg.Inbound.SocksBlockedCount()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_enabled": subCfg.SocksPublicEnabled,
		"allowlist":      subCfg.SocksAllowlist,
		"host":           host,
		"username":       subCfg.SocksUser,
		"password":       subCfg.SocksPass,
		"client_ip":      extractClientIP(r),
		"blocked_count":  blocked,
		"items":          s.buildSocksItems(r.Context(), subCfg, host),
	})
}

func (s *Server) handleSocksExport(w http.ResponseWriter, r *http.Request) {
	subCfg, ok, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil || !ok {
		http.Error(w, "config not initialized", http.StatusInternalServerError)
		return
	}
	host := s.effectivePublicHost(subCfg, r)
	items := s.buildSocksItems(r.Context(), subCfg, host)
	lines := make([]string, 0, len(items))
	for _, it := range items {
		lines = append(lines, it.URI)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
}

func (s *Server) handleSocksPolicyUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicEnabled bool   `json:"public_enabled"`
		Allowlist     string `json:"allowlist"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if _, err := inbound.ParseAllowlist(req.Allowlist); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.SocksPublicEnabled = req.PublicEnabled
	cur.SocksAllowlist = strings.TrimSpace(req.Allowlist)
	cur.UpdatedAt = time.Now().UTC()
	if s.cfg.Inbound != nil {
		if err := s.cfg.Inbound.UpdateSocksPolicy(inbound.SocksPolicy{
			Username:      cur.SocksUser,
			Password:      cur.SocksPass,
			PublicEnabled: cur.SocksPublicEnabled,
			AllowlistRaw:  cur.SocksAllowlist,
		}); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_enabled": cur.SocksPublicEnabled,
		"allowlist":      cur.SocksAllowlist,
	})
}

func (s *Server) handleSocksAuthorizeCurrent(w http.ResponseWriter, r *http.Request) {
	clientIP := extractClientIP(r)
	if clientIP == "" {
		writeErr(w, http.StatusBadRequest, "无法识别当前请求来源 IP")
		return
	}
	if _, err := inbound.ParseAllowlist(clientIP); err != nil {
		writeErr(w, http.StatusBadRequest, "来源 IP 格式异常: "+clientIP)
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.SocksPublicEnabled = true
	cur.SocksAllowlist = clientIP
	cur.UpdatedAt = time.Now().UTC()
	if s.cfg.Inbound != nil {
		if err := s.cfg.Inbound.UpdateSocksPolicy(inbound.SocksPolicy{
			Username:      cur.SocksUser,
			Password:      cur.SocksPass,
			PublicEnabled: true,
			AllowlistRaw:  clientIP,
		}); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"public_enabled": true,
		"allowlist":      clientIP,
		"client_ip":      clientIP,
	})
}

func (s *Server) handleSocksRotateCreds(w http.ResponseWriter, r *http.Request) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	uSuffix, err := subscription.GenerateRandomHex(3)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	newPass, err := subscription.GenerateRandomHex(10)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.SocksUser = "agw_" + uSuffix
	cur.SocksPass = newPass
	cur.UpdatedAt = time.Now().UTC()

	if s.cfg.Inbound != nil {
		_ = s.cfg.Inbound.UpdateSocksPolicy(inbound.SocksPolicy{
			Username:      cur.SocksUser,
			Password:      cur.SocksPass,
			PublicEnabled: cur.SocksPublicEnabled,
			AllowlistRaw:  cur.SocksAllowlist,
		})
	}
	if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"username": cur.SocksUser,
		"password": cur.SocksPass,
	})
}

func (s *Server) handleRecoveryGet(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.cfg.Store.GetV2RouterSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"max_session_age_min":            cfg.MaxSessionAgeMin,
		"healthy_interval_sec":           cfg.HealthyIntervalSec,
		"degraded_interval_sec":          cfg.DegradedIntervalSec,
		"fail_threshold":                 cfg.FailThreshold,
		"cooldown_base_min":              cfg.CooldownBaseMin,
		"max_idle_noise_kbps":            cfg.MaxIdleNoiseKBps,
		"traffic_quota_gb":               cfg.TrafficQuotaGB,
		"traffic_billing_mode":           cfg.TrafficBillingMode,
		"traffic_reset_day":              cfg.TrafficResetDay,
		"vps_api_provider":               cfg.VPSAPIProvider,
		"vps_api_username":               cfg.VPSAPIUsername,
		"vps_api_public_key":             cfg.VPSAPIPublicKey,
		"vps_api_private_key_configured": strings.TrimSpace(cfg.VPSAPIPrivateKey) != "",
		"vps_api_private_key_masked":     maskSecretKey(cfg.VPSAPIPrivateKey),
		"vps_api_server_id":              cfg.VPSAPIServerID,
	})
}

func (s *Server) handleRecoveryPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxSessionAgeMin      int     `json:"max_session_age_min"`
		HealthyIntervalSec    int     `json:"healthy_interval_sec"`
		DegradedIntervalSec   int     `json:"degraded_interval_sec"`
		FailThreshold         int     `json:"fail_threshold"`
		CooldownBaseMin       int     `json:"cooldown_base_min"`
		MaxIdleNoiseKBps      *int    `json:"max_idle_noise_kbps"`
		TrafficQuotaGB        *int    `json:"traffic_quota_gb"`
		TrafficBillingMode    *string `json:"traffic_billing_mode"`
		TrafficResetDay       *int    `json:"traffic_reset_day"`
		VPSAPIProvider        *string `json:"vps_api_provider"`
		VPSAPIUsername        *string `json:"vps_api_username"`
		VPSAPIPublicKey       *string `json:"vps_api_public_key"`
		VPSAPIPrivateKey      *string `json:"vps_api_private_key"`
		VPSAPIPrivateKeyClear bool    `json:"vps_api_clear_private_key"`
		VPSAPIServerID        *string `json:"vps_api_server_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	if req.MaxSessionAgeMin < 15 || req.MaxSessionAgeMin > 120 {
		writeErr(w, http.StatusBadRequest, "防老化刷新周期需在 15～120 分钟之间")
		return
	}
	if req.HealthyIntervalSec < 30 || req.HealthyIntervalSec > 600 {
		writeErr(w, http.StatusBadRequest, "健康检测间隔需在 30～600 秒之间")
		return
	}
	if req.DegradedIntervalSec < 10 || req.DegradedIntervalSec > 180 {
		writeErr(w, http.StatusBadRequest, "异常重检间隔需在 10～180 秒之间")
		return
	}
	if req.FailThreshold < 1 || req.FailThreshold > 10 {
		writeErr(w, http.StatusBadRequest, "连续失败阈值需在 1～10 次之间")
		return
	}
	if req.CooldownBaseMin < 5 || req.CooldownBaseMin > 120 {
		writeErr(w, http.StatusBadRequest, "节点失败基础冷却时长需在 5～120 分钟之间")
		return
	}
	if req.MaxIdleNoiseKBps != nil && (*req.MaxIdleNoiseKBps < 5 || *req.MaxIdleNoiseKBps > 80) {
		writeErr(w, http.StatusBadRequest, "空载背景噪声驱逐阈值需在 5～80 kB/s 之间")
		return
	}
	if req.TrafficQuotaGB != nil && (*req.TrafficQuotaGB < 0 || *req.TrafficQuotaGB > 100000) {
		writeErr(w, http.StatusBadRequest, "月流量配额需在 0～100000 GB 之间（0 表示不限）")
		return
	}
	if req.TrafficBillingMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.TrafficBillingMode))
		if mode != "bidirectional" && mode != "outbound" {
			writeErr(w, http.StatusBadRequest, "流量计费口径仅支持 bidirectional（双向）或 outbound（单向出站）")
			return
		}
		*req.TrafficBillingMode = mode
	}
	if req.TrafficResetDay != nil && (*req.TrafficResetDay < 1 || *req.TrafficResetDay > 28) {
		writeErr(w, http.StatusBadRequest, "每月流量重置日需在 1～28 号之间")
		return
	}
	if req.VPSAPIProvider != nil {
		p := strings.ToLower(strings.TrimSpace(*req.VPSAPIProvider))
		if p != "" && p != "evoxt" {
			writeErr(w, http.StatusBadRequest, "官方流量统计接口目前仅支持留空（不启用）或 evoxt")
			return
		}
		*req.VPSAPIProvider = p
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	cur, err := s.cfg.Store.GetV2RouterSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.MaxSessionAgeMin = req.MaxSessionAgeMin
	cur.HealthyIntervalSec = req.HealthyIntervalSec
	cur.DegradedIntervalSec = req.DegradedIntervalSec
	cur.FailThreshold = req.FailThreshold
	cur.CooldownBaseMin = req.CooldownBaseMin
	if req.MaxIdleNoiseKBps != nil {
		cur.MaxIdleNoiseKBps = *req.MaxIdleNoiseKBps
	}
	if req.TrafficQuotaGB != nil {
		cur.TrafficQuotaGB = *req.TrafficQuotaGB
	}
	if req.TrafficBillingMode != nil {
		cur.TrafficBillingMode = *req.TrafficBillingMode
	}
	if req.TrafficResetDay != nil {
		cur.TrafficResetDay = *req.TrafficResetDay
	}
	vpsAPIChanged := false
	if req.VPSAPIProvider != nil {
		cur.VPSAPIProvider = *req.VPSAPIProvider
		vpsAPIChanged = true
	}
	if req.VPSAPIUsername != nil {
		cur.VPSAPIUsername = strings.TrimSpace(*req.VPSAPIUsername)
		vpsAPIChanged = true
	}
	if req.VPSAPIPublicKey != nil {
		cur.VPSAPIPublicKey = strings.TrimSpace(*req.VPSAPIPublicKey)
		vpsAPIChanged = true
	}
	if req.VPSAPIPrivateKeyClear {
		cur.VPSAPIPrivateKey = ""
		vpsAPIChanged = true
	} else if req.VPSAPIPrivateKey != nil && strings.TrimSpace(*req.VPSAPIPrivateKey) != "" {
		cur.VPSAPIPrivateKey = strings.TrimSpace(*req.VPSAPIPrivateKey)
		vpsAPIChanged = true
	}
	if req.VPSAPIServerID != nil {
		cur.VPSAPIServerID = strings.TrimSpace(*req.VPSAPIServerID)
		vpsAPIChanged = true
	}
	cur.UpdatedAt = time.Now().UTC()
	if err := s.cfg.Store.SaveV2RouterSettings(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if vpsAPIChanged && s.hostTraffic != nil {
		s.hostTraffic.InvalidateOfficialCache()
		if cur.VPSAPIProvider != "" {
			go s.hostTraffic.RefreshOfficialFromStore(context.Background())
		}
	}
	if s.cfg.Router != nil {
		preferOVPN := cur.TrafficBillingMode == "bidirectional"
		s.cfg.Router.UpdateRecoveryPolicy(router.RecoveryPolicy{
			MaxSessionAgeMin:    cur.MaxSessionAgeMin,
			HealthyIntervalSec:  cur.HealthyIntervalSec,
			DegradedIntervalSec: cur.DegradedIntervalSec,
			FailThreshold:       cur.FailThreshold,
			MaxIdleNoiseKBps:    cur.MaxIdleNoiseKBps,
			PreferOpenVPN:       &preferOVPN,
		})
	}
	if s.cfg.Pool != nil {
		s.cfg.Pool.SetCooldownBaseMin(cur.CooldownBaseMin)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"max_session_age_min":            cur.MaxSessionAgeMin,
		"healthy_interval_sec":           cur.HealthyIntervalSec,
		"degraded_interval_sec":          cur.DegradedIntervalSec,
		"fail_threshold":                 cur.FailThreshold,
		"cooldown_base_min":              cur.CooldownBaseMin,
		"max_idle_noise_kbps":            cur.MaxIdleNoiseKBps,
		"traffic_quota_gb":               cur.TrafficQuotaGB,
		"traffic_billing_mode":           cur.TrafficBillingMode,
		"traffic_reset_day":              cur.TrafficResetDay,
		"vps_api_provider":               cur.VPSAPIProvider,
		"vps_api_username":               cur.VPSAPIUsername,
		"vps_api_public_key":             cur.VPSAPIPublicKey,
		"vps_api_private_key_configured": strings.TrimSpace(cur.VPSAPIPrivateKey) != "",
		"vps_api_private_key_masked":     maskSecretKey(cur.VPSAPIPrivateKey),
		"vps_api_server_id":              cur.VPSAPIServerID,
	})
}

func (s *Server) handleOfficialTrafficTest(w http.ResponseWriter, r *http.Request) {
	if s.hostTraffic == nil {
		writeErr(w, http.StatusServiceUnavailable, "流量统计模块未初始化")
		return
	}
	var req struct {
		VPSAPIProvider   string `json:"vps_api_provider"`
		VPSAPIUsername   string `json:"vps_api_username"`
		VPSAPIPublicKey  string `json:"vps_api_public_key"`
		VPSAPIPrivateKey string `json:"vps_api_private_key"`
		VPSAPIServerID   string `json:"vps_api_server_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	saved, _ := s.cfg.Store.GetV2RouterSettings(r.Context())
	provider := strings.ToLower(strings.TrimSpace(req.VPSAPIProvider))
	if provider == "" {
		provider = strings.ToLower(strings.TrimSpace(saved.VPSAPIProvider))
	}
	if provider == "" {
		writeErr(w, http.StatusBadRequest, "请先选择 VPS 官方流量接口类型（如 Evoxt）")
		return
	}
	username := strings.TrimSpace(req.VPSAPIUsername)
	if username == "" {
		username = strings.TrimSpace(saved.VPSAPIUsername)
	}
	pubKey := strings.TrimSpace(req.VPSAPIPublicKey)
	if pubKey == "" {
		pubKey = strings.TrimSpace(saved.VPSAPIPublicKey)
	}
	privKey := strings.TrimSpace(req.VPSAPIPrivateKey)
	if privKey == "" {
		privKey = strings.TrimSpace(saved.VPSAPIPrivateKey)
	}
	serverID := strings.TrimSpace(req.VPSAPIServerID)
	if serverID == "" {
		serverID = strings.TrimSpace(saved.VPSAPIServerID)
	}

	// Update live cache when testing against the currently configured provider.
	cacheResult := provider == strings.ToLower(strings.TrimSpace(saved.VPSAPIProvider)) &&
		username == strings.TrimSpace(saved.VPSAPIUsername) &&
		pubKey == strings.TrimSpace(saved.VPSAPIPublicKey)

	testCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res := s.hostTraffic.TestOfficialTraffic(testCtx, OfficialTrafficConfig{
		Provider:   provider,
		Username:   username,
		PublicKey:  pubKey,
		PrivateKey: privKey,
		ServerID:   serverID,
	}, cacheResult)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdatesStatus(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "更新器未启用")
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Updater.Status())
}

func (s *Server) handleUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "更新器未启用")
		return
	}
	st, err := s.cfg.Updater.Check(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUpdatesApply(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "更新器未启用")
		return
	}
	st, err := s.cfg.Updater.Apply(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUpdatesRollback(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "更新器未启用")
		return
	}
	st, err := s.cfg.Updater.Rollback(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSystemBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "存储未初始化")
		return
	}
	tmpFile, err := os.CreateTemp("", "aimili-backup-*.db")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建备份临时文件失败")
		return
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := s.cfg.Store.BackupToFile(r.Context(), tmpPath); err != nil {
		writeErr(w, http.StatusInternalServerError, "导出一致性数据库备份失败："+err.Error())
		return
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取备份文件失败")
		return
	}
	defer f.Close()

	filename := fmt.Sprintf("aimili-gateway-backup-%s.db", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/x-sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) handleUpdatesConfig(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "存储未初始化")
		return
	}
	var req struct {
		Repo       string `json:"repo"`
		Token      string `json:"token"`
		ClearToken bool   `json:"clear_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	cur, _, err := s.cfg.Store.GetV2SubscriptionConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(req.Repo) != "" {
		cur.GitHubRepo = strings.TrimSpace(req.Repo)
	}
	if req.ClearToken {
		cur.GitHubToken = ""
	} else if strings.TrimSpace(req.Token) != "" {
		cur.GitHubToken = strings.TrimSpace(req.Token)
	}
	cur.UpdatedAt = time.Now().UTC()
	if err := s.cfg.Store.SaveV2SubscriptionConfig(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.cfg.Updater != nil {
		s.cfg.Updater.UpdateConfig(cur.GitHubRepo, cur.GitHubToken)
		writeJSON(w, http.StatusOK, s.cfg.Updater.Status())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repo": cur.GitHubRepo, "has_token": cur.GitHubToken != ""})
}
