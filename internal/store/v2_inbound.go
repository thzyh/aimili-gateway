package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// V2InboundSlot persists a fixed public inbound slot identity so restarts never rotate keys/UUIDs.
type V2InboundSlot struct {
	SlotID            string
	Protocol          string // "vless_reality" | "hysteria2" | "socks5"
	PublicPort        int
	SocksPort         int
	UUID              string
	Hy2Password       string
	RealityPrivateKey string
	RealityPublicKey  string
	RealityShortID    string
	RealitySNI        string
	DesiredCountry    string
	LastNodeID        string
	Enabled           bool
	UpdatedAt         time.Time
}

// V2SubscriptionConfig persists gateway-native subscription token, host/domain, SOCKS5H settings,
// Cloudflare CDN preferred-IP acceleration, Hysteria2 bandwidth tuning, and updater settings.
type V2SubscriptionConfig struct {
	Token              string
	PublicHost         string
	Domain             string
	SocksUser          string
	SocksPass          string
	SocksPublicEnabled bool
	SocksAllowlist     string
	CFEnabled          bool
	CFDomain           string
	CFCleanIP          string
	Hy2UpMbps          int
	Hy2DownMbps        int
	GitHubRepo         string
	GitHubToken        string
	IPAPIIsKey         string
	ProxyCheckKey      string
	ScamalyticsUser    string
	ScamalyticsKey     string
	IP2LocationKey     string
	UpdatedAt          time.Time
}

func (s *Store) UpsertV2InboundSlot(ctx context.Context, slot V2InboundSlot) error {
	if slot.UpdatedAt.IsZero() {
		slot.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_inbound_slots (
			slot_id, protocol, public_port, socks_port, uuid, hy2_password,
			reality_private_key, reality_public_key, reality_short_id, reality_sni, desired_country, last_node_id, enabled, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(slot_id) DO UPDATE SET
			protocol = excluded.protocol,
			public_port = excluded.public_port,
			socks_port = excluded.socks_port,
			uuid = excluded.uuid,
			hy2_password = excluded.hy2_password,
			reality_private_key = excluded.reality_private_key,
			reality_public_key = excluded.reality_public_key,
			reality_short_id = excluded.reality_short_id,
			reality_sni = excluded.reality_sni,
			desired_country = excluded.desired_country,
			last_node_id = COALESCE(NULLIF(excluded.last_node_id, ''), v2_inbound_slots.last_node_id),
			enabled = excluded.enabled,
			updated_at = excluded.updated_at
	`, slot.SlotID, slot.Protocol, slot.PublicPort, slot.SocksPort, slot.UUID, slot.Hy2Password,
		slot.RealityPrivateKey, slot.RealityPublicKey, slot.RealityShortID, slot.RealitySNI,
		slot.DesiredCountry, slot.LastNodeID, boolToInt(slot.Enabled), slot.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) UpdateV2SlotDesiredCountry(ctx context.Context, slotID, country string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE v2_inbound_slots SET desired_country = ?, updated_at = ? WHERE slot_id = ?
	`, country, time.Now().UTC().Format(time.RFC3339), slotID)
	return err
}

func (s *Store) UpdateV2SlotLastNode(ctx context.Context, slotID, nodeID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE v2_inbound_slots SET last_node_id = ?, updated_at = ? WHERE slot_id = ?
	`, nodeID, time.Now().UTC().Format(time.RFC3339), slotID)
	return err
}

func (s *Store) ListV2InboundSlots(ctx context.Context) ([]V2InboundSlot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT slot_id, protocol, public_port, socks_port, uuid, hy2_password,
		       reality_private_key, reality_public_key, reality_short_id, reality_sni, desired_country, last_node_id, enabled, updated_at
		FROM v2_inbound_slots
		ORDER BY slot_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []V2InboundSlot
	for rows.Next() {
		var r V2InboundSlot
		var enabled int
		var ts string
		if err := rows.Scan(&r.SlotID, &r.Protocol, &r.PublicPort, &r.SocksPort, &r.UUID, &r.Hy2Password,
			&r.RealityPrivateKey, &r.RealityPublicKey, &r.RealityShortID, &r.RealitySNI, &r.DesiredCountry, &r.LastNodeID, &enabled, &ts); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		r.UpdatedAt = parseTimeRFC3339(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetV2SubscriptionConfig(ctx context.Context) (V2SubscriptionConfig, bool, error) {
	var r V2SubscriptionConfig
	var socksPub, cfEnabled int
	var ts string
	err := s.db.QueryRowContext(ctx, `
		SELECT token, public_host, domain, socks_user, socks_pass,
		       socks_public_enabled, socks_allowlist,
		       cf_enabled, cf_domain, cf_clean_ip, hy2_up_mbps, hy2_down_mbps,
		       github_repo, github_token,
		       ipapi_is_key, proxycheck_key, scamalytics_user, scamalytics_key, ip2location_key,
		       updated_at
		FROM v2_subscription_config WHERE id = 1
	`).Scan(&r.Token, &r.PublicHost, &r.Domain, &r.SocksUser, &r.SocksPass,
		&socksPub, &r.SocksAllowlist,
		&cfEnabled, &r.CFDomain, &r.CFCleanIP, &r.Hy2UpMbps, &r.Hy2DownMbps,
		&r.GitHubRepo, &r.GitHubToken,
		&r.IPAPIIsKey, &r.ProxyCheckKey, &r.ScamalyticsUser, &r.ScamalyticsKey, &r.IP2LocationKey,
		&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return V2SubscriptionConfig{}, false, nil
	}
	if err != nil {
		return V2SubscriptionConfig{}, false, err
	}
	r.SocksPublicEnabled = socksPub != 0
	r.CFEnabled = cfEnabled != 0
	if r.Hy2UpMbps <= 0 {
		r.Hy2UpMbps = 100
	}
	if r.Hy2DownMbps <= 0 {
		r.Hy2DownMbps = 100
	}
	if r.GitHubRepo == "" {
		r.GitHubRepo = "thzyh/aimili-gateway"
	}
	r.UpdatedAt = parseTimeRFC3339(ts)
	return r, true, nil
}

func (s *Store) SaveV2SubscriptionConfig(ctx context.Context, cfg V2SubscriptionConfig) error {
	if cfg.UpdatedAt.IsZero() {
		cfg.UpdatedAt = time.Now().UTC()
	}
	if cfg.Hy2UpMbps <= 0 {
		cfg.Hy2UpMbps = 100
	}
	if cfg.Hy2DownMbps <= 0 {
		cfg.Hy2DownMbps = 100
	}
	if cfg.GitHubRepo == "" {
		cfg.GitHubRepo = "thzyh/aimili-gateway"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_subscription_config (
			id, token, public_host, domain, socks_user, socks_pass,
			socks_public_enabled, socks_allowlist,
			cf_enabled, cf_domain, cf_clean_ip, hy2_up_mbps, hy2_down_mbps,
			github_repo, github_token,
			ipapi_is_key, proxycheck_key, scamalytics_user, scamalytics_key, ip2location_key,
			updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			token = excluded.token,
			public_host = excluded.public_host,
			domain = excluded.domain,
			socks_user = excluded.socks_user,
			socks_pass = excluded.socks_pass,
			socks_public_enabled = excluded.socks_public_enabled,
			socks_allowlist = excluded.socks_allowlist,
			cf_enabled = excluded.cf_enabled,
			cf_domain = excluded.cf_domain,
			cf_clean_ip = excluded.cf_clean_ip,
			hy2_up_mbps = excluded.hy2_up_mbps,
			hy2_down_mbps = excluded.hy2_down_mbps,
			github_repo = excluded.github_repo,
			github_token = excluded.github_token,
			ipapi_is_key = excluded.ipapi_is_key,
			proxycheck_key = excluded.proxycheck_key,
			scamalytics_user = excluded.scamalytics_user,
			scamalytics_key = excluded.scamalytics_key,
			ip2location_key = excluded.ip2location_key,
			updated_at = excluded.updated_at
	`, cfg.Token, cfg.PublicHost, cfg.Domain, cfg.SocksUser, cfg.SocksPass,
		boolToInt(cfg.SocksPublicEnabled), cfg.SocksAllowlist,
		boolToInt(cfg.CFEnabled), cfg.CFDomain, cfg.CFCleanIP, cfg.Hy2UpMbps, cfg.Hy2DownMbps,
		cfg.GitHubRepo, cfg.GitHubToken,
		cfg.IPAPIIsKey, cfg.ProxyCheckKey, cfg.ScamalyticsUser, cfg.ScamalyticsKey, cfg.IP2LocationKey,
		cfg.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

// ClearLegacyIPIntelKeys wipes deprecated single-key columns in v2_subscription_config
// once migrated into v2_ip_intel_keys so deleted keys never resurrect on restart.
func (s *Store) ClearLegacyIPIntelKeys(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE v2_subscription_config
		SET ipapi_is_key = '',
		    proxycheck_key = '',
		    scamalytics_user = '',
		    scamalytics_key = '',
		    ip2location_key = '',
		    updated_at = ?
		WHERE id = 1
	`, time.Now().UTC().Format(time.RFC3339))
	return err
}
