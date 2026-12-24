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
	Enabled           bool
	UpdatedAt         time.Time
}

// V2SubscriptionConfig persists gateway-native subscription token, host/domain, and SOCKS5 credentials.
type V2SubscriptionConfig struct {
	Token      string
	PublicHost string
	Domain     string
	SocksUser  string
	SocksPass  string
	UpdatedAt  time.Time
}

func (s *Store) UpsertV2InboundSlot(ctx context.Context, slot V2InboundSlot) error {
	if slot.UpdatedAt.IsZero() {
		slot.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_inbound_slots (
			slot_id, protocol, public_port, socks_port, uuid, hy2_password,
			reality_private_key, reality_public_key, reality_short_id, reality_sni, enabled, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
			enabled = excluded.enabled,
			updated_at = excluded.updated_at
	`, slot.SlotID, slot.Protocol, slot.PublicPort, slot.SocksPort, slot.UUID, slot.Hy2Password,
		slot.RealityPrivateKey, slot.RealityPublicKey, slot.RealityShortID, slot.RealitySNI,
		boolToInt(slot.Enabled), slot.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) ListV2InboundSlots(ctx context.Context) ([]V2InboundSlot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT slot_id, protocol, public_port, socks_port, uuid, hy2_password,
		       reality_private_key, reality_public_key, reality_short_id, reality_sni, enabled, updated_at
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
			&r.RealityPrivateKey, &r.RealityPublicKey, &r.RealityShortID, &r.RealitySNI, &enabled, &ts); err != nil {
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
	var ts string
	err := s.db.QueryRowContext(ctx, `
		SELECT token, public_host, domain, socks_user, socks_pass, updated_at
		FROM v2_subscription_config WHERE id = 1
	`).Scan(&r.Token, &r.PublicHost, &r.Domain, &r.SocksUser, &r.SocksPass, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return V2SubscriptionConfig{}, false, nil
	}
	if err != nil {
		return V2SubscriptionConfig{}, false, err
	}
	r.UpdatedAt = parseTimeRFC3339(ts)
	return r, true, nil
}

func (s *Store) SaveV2SubscriptionConfig(ctx context.Context, cfg V2SubscriptionConfig) error {
	if cfg.UpdatedAt.IsZero() {
		cfg.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_subscription_config (id, token, public_host, domain, socks_user, socks_pass, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			token = excluded.token,
			public_host = excluded.public_host,
			domain = excluded.domain,
			socks_user = excluded.socks_user,
			socks_pass = excluded.socks_pass,
			updated_at = excluded.updated_at
	`, cfg.Token, cfg.PublicHost, cfg.Domain, cfg.SocksUser, cfg.SocksPass, cfg.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}
