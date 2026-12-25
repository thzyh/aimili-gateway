package store

import (
	"context"
	"time"
)

// V2IPIntelKey stores one API key entry for an IP intelligence provider, supporting
// multi-key pools, automatic failover rotation when exhausted, and quota tracking.
type V2IPIntelKey struct {
	ID              string
	Provider        string // "ipapi_is" | "proxycheck" | "scamalytics" | "ip2location"
	Label           string
	Username        string
	APIKey          string
	QuotaLimit      int
	QuotaPeriod     string // "daily" | "monthly"
	PeriodKey       string // "YYYY-MM-DD" or "YYYY-MM"
	UsedCount       int
	RemoteRemaining int // >= 0 when synced from provider response; -1 when locally tracked
	ExhaustedUntil  time.Time
	LastStatus      string // "untested" | "valid" | "exhausted" | "invalid"
	LastError       string
	LastUsedAt      time.Time
	CreatedAt       time.Time
}

func (s *Store) ListV2IPIntelKeys(ctx context.Context) ([]V2IPIntelKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, provider, label, username, api_key,
		       quota_limit, quota_period, period_key, used_count, remote_remaining,
		       exhausted_until, last_status, last_error, last_used_at, created_at
		FROM v2_ip_intel_keys
		ORDER BY provider ASC, created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []V2IPIntelKey
	for rows.Next() {
		var k V2IPIntelKey
		var exhaustedStr, lastUsedStr, createdStr string
		if err := rows.Scan(
			&k.ID, &k.Provider, &k.Label, &k.Username, &k.APIKey,
			&k.QuotaLimit, &k.QuotaPeriod, &k.PeriodKey, &k.UsedCount, &k.RemoteRemaining,
			&exhaustedStr, &k.LastStatus, &k.LastError, &lastUsedStr, &createdStr,
		); err != nil {
			return nil, err
		}
		k.ExhaustedUntil = parseTimeRFC3339(exhaustedStr)
		k.LastUsedAt = parseTimeRFC3339(lastUsedStr)
		k.CreatedAt = parseTimeRFC3339(createdStr)
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) UpsertV2IPIntelKey(ctx context.Context, k V2IPIntelKey) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	if k.LastStatus == "" {
		k.LastStatus = "untested"
	}
	exhaustedStr := ""
	if !k.ExhaustedUntil.IsZero() {
		exhaustedStr = k.ExhaustedUntil.UTC().Format(time.RFC3339)
	}
	lastUsedStr := ""
	if !k.LastUsedAt.IsZero() {
		lastUsedStr = k.LastUsedAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_ip_intel_keys (
			id, provider, label, username, api_key,
			quota_limit, quota_period, period_key, used_count, remote_remaining,
			exhausted_until, last_status, last_error, last_used_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			label = excluded.label,
			username = excluded.username,
			api_key = excluded.api_key,
			quota_limit = excluded.quota_limit,
			quota_period = excluded.quota_period,
			period_key = excluded.period_key,
			used_count = excluded.used_count,
			remote_remaining = excluded.remote_remaining,
			exhausted_until = excluded.exhausted_until,
			last_status = excluded.last_status,
			last_error = excluded.last_error,
			last_used_at = excluded.last_used_at
	`, k.ID, k.Provider, k.Label, k.Username, k.APIKey,
		k.QuotaLimit, k.QuotaPeriod, k.PeriodKey, k.UsedCount, k.RemoteRemaining,
		exhaustedStr, k.LastStatus, k.LastError, lastUsedStr, k.CreatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) DeleteV2IPIntelKey(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM v2_ip_intel_keys WHERE id = ?`, id)
	return err
}
