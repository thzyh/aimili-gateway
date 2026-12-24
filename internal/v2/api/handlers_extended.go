package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"runtime/debug"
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
	snap := s.cfg.Router.Snapshot()
	var target *router.TunnelSnapshot
	for _, sl := range snap.Slots {
		if sl.SlotID == slotID && sl.Active != nil {
			target = sl.Active
			break
		}
	}
	if target == nil {
		return SpeedtestRecord{}, fmt.Errorf("该出口当前离线")
	}
	cand, err := s.resolveCandidate(ctx, target.NodeID, target.Country)
	if err != nil {
		cand = tunnel.CandidateNode{ID: target.NodeID, IP: target.IP, Country: target.Country, SEPort: target.RemotePort}
	}
	sess, err := s.cfg.Provider.Dial(ctx, cand)
	if err != nil {
		return SpeedtestRecord{}, fmt.Errorf("测速连接失败: %w", err)
	}
	defer sess.Close()
	res, err := s.cfg.Provider.Speedtest(ctx, sess, 1500000)
	if err != nil {
		return SpeedtestRecord{}, fmt.Errorf("下载测速失败: %w", err)
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.slotSpeedtests[slotID] = rec
	s.speedMu.Unlock()
	if s.cfg.Router != nil {
		s.cfg.Router.RecordEvent("success", strings.Replace(slotID, "slot-", "出口 ", 1), "测速完成",
			fmt.Sprintf("%.2f Mbps · 首包 %dms（%s）", rec.DownloadMbps, rec.TTFBMs, rec.Diagnosis))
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
	if s.cfg.Router != nil {
		s.cfg.Router.RecordEvent("info", "账户安全", "修改密码", "管理员密码已更新，历史会话已吊销")
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleEventsLog(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Router == nil {
		writeJSON(w, http.StatusOK, []router.RuntimeEvent{})
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.Router.Events(100))
}

func (s *Server) handleSlotCheck(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.CheckSlot(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "连通性检测失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSlotForceRefresh(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.ForceRefreshSlot(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "主动防老化刷新失败: "+err.Error())
		return
	}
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
	label := "不限国家"
	if country != "" {
		label = "优先锁定 " + country
	}
	s.cfg.Router.RecordEvent("info", strings.Replace(slotID, "slot-", "出口 ", 1), "国家偏好", "已设置为 "+label)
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
		writeErr(w, http.StatusBadRequest, "未找到可用候选节点: "+err.Error())
		return
	}
	snap, err := s.cfg.Router.SetDedicatedStandby(r.Context(), slotID, cand)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "设置专属热备失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleStandbySpeedtest(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	res, err := s.cfg.Router.SpeedtestDedicatedStandby(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "专属热备测速失败: "+err.Error())
		return
	}
	rec := buildSpeedtestRecord(res)
	s.speedMu.Lock()
	s.standbySpeedtests[slotID] = rec
	s.speedMu.Unlock()
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleStandbyRetry(w http.ResponseWriter, r *http.Request) {
	slotID := r.PathValue("id")
	snap, err := s.cfg.Router.RetryDedicatedStandby(r.Context(), slotID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "重补专属热备失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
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
	if s.cfg.Router != nil {
		if nodeID == "" {
			s.cfg.Router.RecordEvent("info", "候选池", "解除冷却", "已清空全部节点失败冷却状态")
		} else {
			s.cfg.Router.RecordEvent("info", "候选池", "解除冷却", "已解除节点 "+nodeID+" 的冷却状态")
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"candidates": s.cfg.Pool.Candidates(),
	})
}

func extractClientIP(r *http.Request) string {
	for _, hdr := range []string{"CF-Connecting-IP", "X-Real-IP", "X-Forwarded-For"} {
		if v := strings.TrimSpace(r.Header.Get(hdr)); v != "" {
			first := strings.TrimSpace(strings.Split(v, ",")[0])
			if addr, err := netip.ParseAddr(first); err == nil {
				return addr.Unmap().String()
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
	if s.cfg.Router != nil {
		stateTxt := "仅本机回环"
		if cur.SocksPublicEnabled {
			stateTxt = "已开放公网"
		}
		s.cfg.Router.RecordEvent("info", "SOCKS5H", "访问策略", "已更新为："+stateTxt)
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
	if s.cfg.Router != nil {
		s.cfg.Router.RecordEvent("success", "SOCKS5H", "快速授权", "已开启公网并仅放行当前 IP："+clientIP)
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
	if s.cfg.Router != nil {
		s.cfg.Router.RecordEvent("warning", "SOCKS5H", "轮换凭据", "已随机更换全部 SOCKS5H 用户名与密码（零中断生效）")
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
	writeJSON(w, http.StatusOK, map[string]int{
		"max_session_age_min":   cfg.MaxSessionAgeMin,
		"healthy_interval_sec":  cfg.HealthyIntervalSec,
		"degraded_interval_sec": cfg.DegradedIntervalSec,
		"fail_threshold":        cfg.FailThreshold,
		"cooldown_base_min":     cfg.CooldownBaseMin,
	})
}

func (s *Server) handleRecoveryPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxSessionAgeMin    int `json:"max_session_age_min"`
		HealthyIntervalSec  int `json:"healthy_interval_sec"`
		DegradedIntervalSec int `json:"degraded_interval_sec"`
		FailThreshold       int `json:"fail_threshold"`
		CooldownBaseMin     int `json:"cooldown_base_min"`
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
		req.CooldownBaseMin = 15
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
	cur.UpdatedAt = time.Now().UTC()
	if err := s.cfg.Store.SaveV2RouterSettings(r.Context(), cur); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.cfg.Router != nil {
		s.cfg.Router.UpdateRecoveryPolicy(router.RecoveryPolicy{
			MaxSessionAgeMin:    cur.MaxSessionAgeMin,
			HealthyIntervalSec:  cur.HealthyIntervalSec,
			DegradedIntervalSec: cur.DegradedIntervalSec,
			FailThreshold:       cur.FailThreshold,
		})
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"max_session_age_min":   cur.MaxSessionAgeMin,
		"healthy_interval_sec":  cur.HealthyIntervalSec,
		"degraded_interval_sec": cur.DegradedIntervalSec,
		"fail_threshold":        cur.FailThreshold,
		"cooldown_base_min":     cur.CooldownBaseMin,
	})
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
