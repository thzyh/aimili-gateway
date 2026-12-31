package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultEvoxtAPIBaseURL = "https://api.evoxt.com"
	officialTrafficTTL     = 5 * time.Minute
	officialTrafficErrTTL  = 60 * time.Second
)

// OfficialTrafficSummary represents authoritative monthly bandwidth usage fetched directly
// from a supported VPS provider API (currently Evoxt GET /listserver).
type OfficialTrafficSummary struct {
	Configured    bool    `json:"configured"`
	Available     bool    `json:"available"`
	Provider      string  `json:"provider"`
	ProviderLabel string  `json:"provider_label"`
	ServerName    string  `json:"server_name,omitempty"`
	QuotaGB       float64 `json:"quota_gb"`
	UsedGB        float64 `json:"used_gb"`
	RemainingGB   float64 `json:"remaining_gb"`
	UsedPercent   float64 `json:"used_percent"`
	NextResetDate string  `json:"next_reset_date,omitempty"`
	FetchedAt     string  `json:"fetched_at,omitempty"`
	Error         string  `json:"error,omitempty"`
}

// OfficialTrafficConfig holds credentials & target selector for querying a VPS provider API.
type OfficialTrafficConfig struct {
	Provider   string
	Username   string
	PublicKey  string
	PrivateKey string
	ServerID   string // Optional Evoxt serviceid or serverip; falls back to gateway public_host
}

// flexFloat64 parses JSON numbers or quoted numeric strings (e.g. "1.34" or 1.34).
type flexFloat64 float64

func (f *flexFloat64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		unq, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		s = strings.TrimSpace(unq)
	}
	if s == "" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexFloat64(v)
	return nil
}

func vpsProviderLabel(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "evoxt":
		return "Evoxt 官方"
	default:
		return strings.TrimSpace(provider)
	}
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func fetchEvoxtOfficialTraffic(ctx context.Context, client *http.Client, baseURL string, cfg OfficialTrafficConfig, fallbackPublicHost string, now time.Time) OfficialTrafficSummary {
	out := OfficialTrafficSummary{
		Configured:    true,
		Provider:      "evoxt",
		ProviderLabel: vpsProviderLabel("evoxt"),
	}
	username := strings.TrimSpace(cfg.Username)
	pubKey := strings.TrimSpace(cfg.PublicKey)
	privKey := strings.TrimSpace(cfg.PrivateKey)
	target := strings.TrimSpace(cfg.ServerID)
	if target == "" {
		target = strings.TrimSpace(fallbackPublicHost)
	}
	if username == "" || pubKey == "" || privKey == "" {
		out.Error = "Evoxt 官方流量配置不完整（需填写账号用户名、Public Key 与 Private Key）"
		return out
	}
	if target == "" {
		out.Error = "缺少服务器标识（请填写 Evoxt Service ID 或确保已配置本机公网 IP）"
		return out
	}

	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = defaultEvoxtAPIBaseURL
	}
	q := url.Values{}
	q.Set("username", username)
	if isDigitsOnly(target) {
		q.Set("serviceid", target)
	} else {
		q.Set("serverip", target)
	}
	reqURL := base + "/listserver?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		out.Error = "构造 Evoxt API 请求失败"
		return out
	}
	authToken := base64.StdEncoding.EncodeToString([]byte(pubKey + ":" + privKey))
	req.Header.Set("Authorization", "Basic "+authToken)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			out.Error = "连接 Evoxt API 超时，请稍后重试"
		} else {
			out.Error = "请求 Evoxt API 失败：" + err.Error()
		}
		return out
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		out.Error = "读取 Evoxt API 响应失败"
		return out
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		out.Error = fmt.Sprintf("Evoxt API 鉴权被拒（HTTP %d），请检查 Public/Private Key、账号用户名及 IP 白名单是否已加入本机公网 IP", resp.StatusCode)
		return out
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		out.Error = "Evoxt API 触发频率限制（429），稍后自动重试"
		return out
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &errBody)
		if strings.TrimSpace(errBody.Error) != "" {
			out.Error = fmt.Sprintf("Evoxt API 返回错误（HTTP %d）：%s", resp.StatusCode, strings.TrimSpace(errBody.Error))
		} else {
			out.Error = fmt.Sprintf("Evoxt API 返回异常状态（HTTP %d）", resp.StatusCode)
		}
		return out
	}

	var parsed struct {
		Name          string      `json:"name"`
		Hostname      string      `json:"hostname"`
		Bandwidth     flexFloat64 `json:"bandwidth"`
		UsedBandwidth flexFloat64 `json:"used_bandwidth"`
		NextDueDate   string      `json:"nextduedate"`
		Error         string      `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		out.Error = "解析 Evoxt API 返回数据失败"
		return out
	}
	if strings.TrimSpace(parsed.Error) != "" {
		out.Error = "Evoxt API 返回错误：" + strings.TrimSpace(parsed.Error)
		return out
	}
	quotaGB := float64(parsed.Bandwidth)
	usedGB := float64(parsed.UsedBandwidth)
	if quotaGB < 0 || math.IsNaN(quotaGB) || math.IsInf(quotaGB, 0) {
		quotaGB = 0
	}
	if usedGB < 0 || math.IsNaN(usedGB) || math.IsInf(usedGB, 0) {
		usedGB = 0
	}
	if quotaGB == 0 && strings.TrimSpace(parsed.Name) == "" && strings.TrimSpace(parsed.Hostname) == "" {
		out.Error = "Evoxt API 未返回有效服务器流量字段，请确认 Service ID 或本机公网 IP 是否匹配"
		return out
	}

	remainingGB := 0.0
	usedPct := 0.0
	if quotaGB > 0 {
		if quotaGB > usedGB {
			remainingGB = quotaGB - usedGB
		}
		usedPct = round1(usedGB / quotaGB * 100.0)
	}
	serverName := strings.TrimSpace(parsed.Name)
	if serverName == "" {
		serverName = strings.TrimSpace(parsed.Hostname)
	}

	out.Available = true
	out.ServerName = serverName
	out.QuotaGB = math.Round(quotaGB*100) / 100
	out.UsedGB = math.Round(usedGB*100) / 100
	out.RemainingGB = math.Round(remainingGB*100) / 100
	out.UsedPercent = usedPct
	out.NextResetDate = strings.TrimSpace(parsed.NextDueDate)
	out.FetchedAt = now.UTC().Format(time.RFC3339)
	return out
}
