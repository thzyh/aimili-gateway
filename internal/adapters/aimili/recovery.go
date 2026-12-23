package aimili

import (
	"context"
	"fmt"
	"net/http"
)

type RecoverySettings struct {
	FailureThreshold         int  `json:"failureThreshold"`
	HealthIntervalSeconds    int  `json:"healthIntervalSeconds"`
	StandbyIntervalSeconds   int  `json:"standbyIntervalSeconds"`
	StandbyFailureThreshold  int  `json:"standbyFailureThreshold"`
	DialTimeoutSeconds       int  `json:"dialTimeoutSeconds"`
	CandidatesPerRound       int  `json:"candidatesPerRound"`
	MaxConcurrentDials       int  `json:"maxConcurrentDials"`
	RetryInitialSeconds      int  `json:"retryInitialSeconds"`
	RetryMaxSeconds          int  `json:"retryMaxSeconds"`
	CandidateCooldownSeconds int  `json:"candidateCooldownSeconds"`
	RecoveryBudgetSeconds    int  `json:"recoveryBudgetSeconds"`
	FreshnessSeconds         int  `json:"freshnessSeconds"`
	AllowCrossCountry          bool  `json:"allowCrossCountry"`
	AllowDatacenter            bool  `json:"allowDatacenter"`
	AutoPromoteFavoriteStandby *bool `json:"autoPromoteFavoriteStandby,omitempty"`
	PreferResidentialRefresh   *bool `json:"preferResidentialRefresh,omitempty"`
}

type Recovery struct {
	Settings            RecoverySettings         `json:"settings"`
	Bounds              map[string][]int         `json:"bounds"`
	ActiveTargets       []DedicatedStandbyConfig `json:"activeTargets"`
	ActiveTargetCount   int                      `json:"activeTargetCount"`
	StandbyTargetCount  int                      `json:"standbyTargetCount"`
	RegularExitSlotsMax int                      `json:"regularExitSlotsMax"`
	AutoManaged         bool                     `json:"autoManaged"`
	IPQualityStatus     string                   `json:"ipQualityStatus"`
}

func (c *Client) Recovery(ctx context.Context) (Recovery, error) {
	var result Recovery
	err := c.do(ctx, c.readTimeout, http.MethodGet, "control/v1/recovery", nil, &result)
	return result, err
}

func (c *Client) UpdateRecovery(ctx context.Context, settings RecoverySettings) (Recovery, error) {
	var result Recovery
	input := struct {
		Settings RecoverySettings `json:"settings"`
	}{settings}
	err := c.do(ctx, c.operationTimeout, http.MethodPut, "control/v1/recovery", input, &result)
	return result, err
}

func (c *Client) RetryDedicatedStandby(ctx context.Context, index int) error {
	var result struct{}
	return c.do(ctx, c.readTimeout, http.MethodPost, fmt.Sprintf("control/v1/standbys/%d/retry", index), struct{}{}, &result)
}

type PromoteStandbyResult struct {
	Target    string `json:"target"`
	Swapped   bool   `json:"swapped"`
	NodeID    string `json:"node_id"`
	ExitIP    string `json:"exit_ip"`
	Country   string `json:"country"`
	ProxyType string `json:"proxy_type"`
}

func (c *Client) PromoteDedicatedStandby(ctx context.Context, index int, swap bool) (PromoteStandbyResult, error) {
	input := struct {
		Swap bool `json:"swap"`
	}{Swap: swap}
	var result PromoteStandbyResult
	err := c.do(ctx, c.operationTimeout, http.MethodPost, fmt.Sprintf("control/v1/standbys/%d/promote", index), input, &result)
	return result, err
}

type FavoriteNode struct {
	ID            string  `json:"id"`
	NodeID        string  `json:"node_id"`
	IP            string  `json:"ip"`
	ExitIP        string  `json:"exit_ip"`
	CountryShort  string  `json:"country_short"`
	Country       string  `json:"country"`
	ProxyType     string  `json:"proxy_type"`
	IPQuality     string  `json:"ip_quality,omitempty"`
	Owner         string  `json:"owner,omitempty"`
	Note          string  `json:"note,omitempty"`
	CreatedAt     float64 `json:"created_at"`
	UpdatedAt     float64 `json:"updated_at"`
	LastSeenAt    float64 `json:"last_seen_at"`
	Online        bool    `json:"online,omitempty"`
	MatchedNodeID string  `json:"matched_node_id,omitempty"`
	LatencyMS      int      `json:"latency_ms,omitempty"`
	InUseBy        string   `json:"in_use_by,omitempty"`
	QualityScore   float64  `json:"quality_score,omitempty"`
	QualityReasons []string `json:"quality_reasons,omitempty"`
	Proto          string   `json:"proto,omitempty"`
}

type FavoriteList struct {
	Items    []FavoriteNode `json:"items"`
	MaxItems int            `json:"max_items"`
}

type SaveFavoriteRequest struct {
	NodeID       string  `json:"node_id,omitempty"`
	IP           string  `json:"ip,omitempty"`
	ExitIP       string  `json:"exit_ip,omitempty"`
	CountryShort string  `json:"country_short,omitempty"`
	Country      string  `json:"country,omitempty"`
	ProxyType    string  `json:"proxy_type,omitempty"`
	IPQuality    string  `json:"ip_quality,omitempty"`
	Owner        string  `json:"owner,omitempty"`
	Note         *string `json:"note,omitempty"`
}

func (c *Client) Favorites(ctx context.Context) (FavoriteList, error) {
	var result FavoriteList
	err := c.do(ctx, c.readTimeout, http.MethodGet, "control/v1/favorites", nil, &result)
	if result.Items == nil {
		result.Items = []FavoriteNode{}
	}
	return result, err
}

func (c *Client) SaveFavorite(ctx context.Context, req SaveFavoriteRequest) (FavoriteNode, error) {
	var result struct {
		Item FavoriteNode `json:"item"`
	}
	err := c.do(ctx, c.readTimeout, http.MethodPost, "control/v1/favorites", req, &result)
	return result.Item, err
}

func (c *Client) UpdateFavoriteNote(ctx context.Context, id string, note string) (FavoriteNode, error) {
	input := struct {
		Note string `json:"note"`
	}{Note: note}
	var result struct {
		Item FavoriteNode `json:"item"`
	}
	err := c.do(ctx, c.readTimeout, http.MethodPatch, fmt.Sprintf("control/v1/favorites/%s", id), input, &result)
	return result.Item, err
}

func (c *Client) DeleteFavorite(ctx context.Context, id string) error {
	return c.do(ctx, c.readTimeout, http.MethodDelete, fmt.Sprintf("control/v1/favorites/%s", id), nil, nil)
}

type SpeedtestResult struct {
	Target         string  `json:"target"`
	NodeID         string  `json:"node_id"`
	SpeedtestOK    bool    `json:"speedtest_ok"`
	TTFBMS         int     `json:"ttfb_ms"`
	DownloadBPS    int64   `json:"download_bps"`
	Bytes          int64   `json:"bytes"`
	TestedAt       float64 `json:"tested_at"`
	DNSTimeouts15m int     `json:"dns_timeouts_15m"`
	Diagnosis      string  `json:"diagnosis"`
	Error          string  `json:"error,omitempty"`
	Cached         bool    `json:"cached"`
}

func (c *Client) SpeedtestMain(ctx context.Context) (SpeedtestResult, error) {
	var result SpeedtestResult
	err := c.do(ctx, c.operationTimeout, http.MethodPost, "control/v1/main/speedtest", struct{}{}, &result)
	return result, err
}

func (c *Client) SpeedtestSlot(ctx context.Context, slot int) (SpeedtestResult, error) {
	var result SpeedtestResult
	err := c.do(ctx, c.operationTimeout, http.MethodPost, fmt.Sprintf("control/v1/slots/%d/speedtest", slot), struct{}{}, &result)
	return result, err
}

func (c *Client) SpeedtestStandby(ctx context.Context, index int) (SpeedtestResult, error) {
	var result SpeedtestResult
	err := c.do(ctx, c.operationTimeout, http.MethodPost, fmt.Sprintf("control/v1/standbys/%d/speedtest", index), struct{}{}, &result)
	return result, err
}

func (c *Client) SpeedtestCandidate(ctx context.Context, candidateID string) (SpeedtestResult, error) {
	input := struct {
		CandidateID string `json:"candidateId"`
	}{CandidateID: candidateID}
	var result SpeedtestResult
	err := c.do(ctx, c.operationTimeout, http.MethodPost, "control/v1/candidates/speedtest", input, &result)
	return result, err
}
