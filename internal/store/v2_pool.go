package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// V2Favorite represents a persisted favorite VPN Gate node.
type V2Favorite struct {
	NodeID    string
	IP        string
	HostName  string
	Country   string
	Note      string
	CreatedAt time.Time
}

// V2HomeHistoryRecord stores rolling 48h residential stability stats for node recall,
// plus observed session lifetime (EMA) and recent measured download speed cache.
type V2HomeHistoryRecord struct {
	NodeID               string
	IP                   string
	HostName             string
	Country              string
	Region               string
	City                 string
	OVPNConfig           string
	OVPNProto            string
	OVPNPort             int
	SEPort               int
	IsHome               bool
	RecentChecks         int
	RecentOK             int
	ConsecOK             int
	LastTwoOK            bool
	AvgTTFBMs            int64
	AvgLifeSeconds       float64
	LifeSamples          int
	MeasuredDownloadMbps float64
	MeasuredSpeedAt      time.Time
	LastSeenAt           time.Time
	LastOKAt             time.Time
}

// V2IPEnrichRecord caches ip-api.com/batch classification results (6h TTL).
type V2IPEnrichRecord struct {
	IP          string
	CountryCode string
	Region      string
	City        string
	ISP         string
	Org         string
	Hosting     bool
	Proxy       bool
	Mobile      bool
	FetchedAt   time.Time
}

// V2CooldownRecord persists cross-slot tiered failure cooldown state.
type V2CooldownRecord struct {
	NodeID        string
	FailCount     int
	CooldownUntil time.Time
	LastReason    string
	UpdatedAt     time.Time
}

// V2CatalogCacheRecord persists the last good parsed upstream catalog snapshot.
type V2CatalogCacheRecord struct {
	Source      string
	PayloadJSON string
	FetchedAt   time.Time
}

// V2RouterSettings persists active slot count, standby mode, candidate pool capacity,
// advanced recovery / anti-aging timing parameters, idle noise eviction threshold,
// and VPS monthly traffic quota accounting preferences.
type V2RouterSettings struct {
	SlotCount           int
	StandbyMode         string
	SharedStandbySize   int
	PoolCapacity        int
	MaxSessionAgeMin    int
	HealthyIntervalSec  int
	DegradedIntervalSec int
	FailThreshold       int
	CooldownBaseMin     int
	MaxIdleNoiseKBps    int
	TrafficQuotaGB      int
	TrafficBillingMode  string
	TrafficResetDay     int
	VPSAPIProvider      string
	VPSAPIUsername      string
	VPSAPIPublicKey     string
	VPSAPIPrivateKey    string
	VPSAPIServerID      string
	UpdatedAt           time.Time
}

// V2HostTrafficDay stores cumulative real NIC RX/TX bytes for a single UTC calendar day.
type V2HostTrafficDay struct {
	Day       string
	RXBytes   int64
	TXBytes   int64
	UpdatedAt time.Time
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func parseTimeRFC3339(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, raw)
	return t
}

func (s *Store) UpsertV2Favorite(ctx context.Context, fav V2Favorite) error {
	if fav.CreatedAt.IsZero() {
		fav.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_favorites (node_id, ip, host_name, country, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET
			ip = excluded.ip,
			host_name = excluded.host_name,
			country = excluded.country,
			note = excluded.note
	`, fav.NodeID, fav.IP, fav.HostName, fav.Country, fav.Note, fav.CreatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) DeleteV2Favorite(ctx context.Context, nodeID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM v2_favorites WHERE node_id = ?`, nodeID)
	return err
}

func (s *Store) UpdateV2FavoriteNote(ctx context.Context, nodeID, note string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE v2_favorites SET note = ? WHERE node_id = ?`, note, nodeID)
	return err
}

func (s *Store) ListV2Favorites(ctx context.Context) ([]V2Favorite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT node_id, ip, host_name, country, note, created_at FROM v2_favorites ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []V2Favorite
	for rows.Next() {
		var r V2Favorite
		var ts string
		if err := rows.Scan(&r.NodeID, &r.IP, &r.HostName, &r.Country, &r.Note, &ts); err != nil {
			return nil, err
		}
		r.CreatedAt = parseTimeRFC3339(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertV2HomeHistory(ctx context.Context, rec V2HomeHistoryRecord) error {
	if rec.LastSeenAt.IsZero() {
		rec.LastSeenAt = time.Now().UTC()
	}
	lastOK := ""
	if !rec.LastOKAt.IsZero() {
		lastOK = rec.LastOKAt.UTC().Format(time.RFC3339)
	}
	measuredAt := ""
	if !rec.MeasuredSpeedAt.IsZero() {
		measuredAt = rec.MeasuredSpeedAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_home_history (
			node_id, ip, host_name, country, region, city, ovpn_config, ovpn_proto, ovpn_port, se_port,
			is_home, recent_checks, recent_ok, consec_ok, last_two_ok, avg_ttfb_ms,
			avg_life_seconds, life_samples, measured_download_mbps, measured_speed_at,
			last_seen_at, last_ok_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET
			ip = excluded.ip,
			host_name = excluded.host_name,
			country = excluded.country,
			region = CASE WHEN excluded.region != '' THEN excluded.region ELSE v2_home_history.region END,
			city = CASE WHEN excluded.city != '' THEN excluded.city ELSE v2_home_history.city END,
			ovpn_config = CASE WHEN excluded.ovpn_config != '' THEN excluded.ovpn_config ELSE v2_home_history.ovpn_config END,
			ovpn_proto = CASE WHEN excluded.ovpn_proto != '' THEN excluded.ovpn_proto ELSE v2_home_history.ovpn_proto END,
			ovpn_port = CASE WHEN excluded.ovpn_port > 0 THEN excluded.ovpn_port ELSE v2_home_history.ovpn_port END,
			se_port = CASE WHEN excluded.se_port > 0 THEN excluded.se_port ELSE v2_home_history.se_port END,
			is_home = excluded.is_home,
			recent_checks = excluded.recent_checks,
			recent_ok = excluded.recent_ok,
			consec_ok = excluded.consec_ok,
			last_two_ok = excluded.last_two_ok,
			avg_ttfb_ms = excluded.avg_ttfb_ms,
			avg_life_seconds = CASE WHEN excluded.life_samples > 0 THEN excluded.avg_life_seconds ELSE v2_home_history.avg_life_seconds END,
			life_samples = CASE WHEN excluded.life_samples > 0 THEN excluded.life_samples ELSE v2_home_history.life_samples END,
			measured_download_mbps = CASE WHEN excluded.measured_download_mbps > 0 THEN excluded.measured_download_mbps ELSE v2_home_history.measured_download_mbps END,
			measured_speed_at = CASE WHEN excluded.measured_speed_at != '' THEN excluded.measured_speed_at ELSE v2_home_history.measured_speed_at END,
			last_seen_at = excluded.last_seen_at,
			last_ok_at = CASE WHEN excluded.last_ok_at != '' THEN excluded.last_ok_at ELSE v2_home_history.last_ok_at END
	`, rec.NodeID, rec.IP, rec.HostName, rec.Country, rec.Region, rec.City, rec.OVPNConfig, rec.OVPNProto, rec.OVPNPort, rec.SEPort,
		boolToInt(rec.IsHome), rec.RecentChecks, rec.RecentOK, rec.ConsecOK, boolToInt(rec.LastTwoOK), rec.AvgTTFBMs,
		rec.AvgLifeSeconds, rec.LifeSamples, rec.MeasuredDownloadMbps, measuredAt,
		rec.LastSeenAt.UTC().Format(time.RFC3339), lastOK)
	return err
}

func (s *Store) ListV2HomeHistorySince(ctx context.Context, since time.Time) ([]V2HomeHistoryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT node_id, ip, host_name, country, region, city, ovpn_config, ovpn_proto, ovpn_port, se_port,
		       is_home, recent_checks, recent_ok, consec_ok, last_two_ok, avg_ttfb_ms,
		       avg_life_seconds, life_samples, measured_download_mbps, measured_speed_at,
		       last_seen_at, last_ok_at
		FROM v2_home_history
		WHERE last_seen_at >= ?
		ORDER BY last_ok_at DESC
	`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []V2HomeHistoryRecord
	for rows.Next() {
		var r V2HomeHistoryRecord
		var isHome, lastTwo int
		var measuredStr, seenStr, okStr string
		if err := rows.Scan(&r.NodeID, &r.IP, &r.HostName, &r.Country, &r.Region, &r.City, &r.OVPNConfig, &r.OVPNProto, &r.OVPNPort, &r.SEPort,
			&isHome, &r.RecentChecks, &r.RecentOK, &r.ConsecOK, &lastTwo, &r.AvgTTFBMs,
			&r.AvgLifeSeconds, &r.LifeSamples, &r.MeasuredDownloadMbps, &measuredStr,
			&seenStr, &okStr); err != nil {
			return nil, err
		}
		r.IsHome = isHome != 0
		r.LastTwoOK = lastTwo != 0
		r.MeasuredSpeedAt = parseTimeRFC3339(measuredStr)
		r.LastSeenAt = parseTimeRFC3339(seenStr)
		r.LastOKAt = parseTimeRFC3339(okStr)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertV2IPEnrich(ctx context.Context, rec V2IPEnrichRecord) error {
	if rec.FetchedAt.IsZero() {
		rec.FetchedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_ip_enrich_cache (ip, country_code, region, city, isp, org, hosting, proxy, mobile, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(ip) DO UPDATE SET
			country_code = excluded.country_code,
			region = excluded.region,
			city = excluded.city,
			isp = excluded.isp,
			org = excluded.org,
			hosting = excluded.hosting,
			proxy = excluded.proxy,
			mobile = excluded.mobile,
			fetched_at = excluded.fetched_at
	`, rec.IP, rec.CountryCode, rec.Region, rec.City, rec.ISP, rec.Org, boolToInt(rec.Hosting), boolToInt(rec.Proxy), boolToInt(rec.Mobile),
		rec.FetchedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) ListV2IPEnrichSince(ctx context.Context, since time.Time) (map[string]V2IPEnrichRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ip, country_code, region, city, isp, org, hosting, proxy, mobile, fetched_at
		FROM v2_ip_enrich_cache
		WHERE fetched_at >= ?
	`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]V2IPEnrichRecord)
	for rows.Next() {
		var r V2IPEnrichRecord
		var h, p, m int
		var ts string
		if err := rows.Scan(&r.IP, &r.CountryCode, &r.Region, &r.City, &r.ISP, &r.Org, &h, &p, &m, &ts); err != nil {
			return nil, err
		}
		r.Hosting = h != 0
		r.Proxy = p != 0
		r.Mobile = m != 0
		r.FetchedAt = parseTimeRFC3339(ts)
		out[r.IP] = r
	}
	return out, rows.Err()
}

func (s *Store) UpsertV2Cooldown(ctx context.Context, rec V2CooldownRecord) error {
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_node_cooldowns (node_id, fail_count, cooldown_until, last_reason, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET
			fail_count = excluded.fail_count,
			cooldown_until = excluded.cooldown_until,
			last_reason = excluded.last_reason,
			updated_at = excluded.updated_at
	`, rec.NodeID, rec.FailCount, rec.CooldownUntil.UTC().Format(time.RFC3339), rec.LastReason, rec.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) ListV2ActiveCooldowns(ctx context.Context, now time.Time) (map[string]V2CooldownRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT node_id, fail_count, cooldown_until, last_reason, updated_at
		FROM v2_node_cooldowns
		WHERE cooldown_until > ?
	`, now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]V2CooldownRecord)
	for rows.Next() {
		var r V2CooldownRecord
		var untilStr, updStr string
		if err := rows.Scan(&r.NodeID, &r.FailCount, &untilStr, &r.LastReason, &updStr); err != nil {
			return nil, err
		}
		r.CooldownUntil = parseTimeRFC3339(untilStr)
		r.UpdatedAt = parseTimeRFC3339(updStr)
		out[r.NodeID] = r
	}
	return out, rows.Err()
}

func (s *Store) DeleteV2Cooldown(ctx context.Context, nodeID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM v2_node_cooldowns WHERE node_id = ?`, nodeID)
	return err
}

func (s *Store) ClearAllV2Cooldowns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM v2_node_cooldowns`)
	return err
}

// PruneExpiredV2Caches removes stale IP enrichment cache rows and already-expired cooldown records
// so SQLite stays compact on 512 MiB VPS instances.
func (s *Store) PruneExpiredV2Caches(ctx context.Context, enrichBefore, now time.Time) (int64, int64, error) {
	res1, err := s.db.ExecContext(ctx, `DELETE FROM v2_ip_enrich_cache WHERE fetched_at < ?`, enrichBefore.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, 0, err
	}
	n1, _ := res1.RowsAffected()
	res2, err := s.db.ExecContext(ctx, `DELETE FROM v2_node_cooldowns WHERE cooldown_until <= ?`, now.UTC().Format(time.RFC3339))
	if err != nil {
		return n1, 0, err
	}
	n2, _ := res2.RowsAffected()
	return n1, n2, nil
}

func (s *Store) SaveV2CatalogCache(ctx context.Context, rec V2CatalogCacheRecord) error {
	if rec.FetchedAt.IsZero() {
		rec.FetchedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_catalog_cache (id, source, payload_json, fetched_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			source = excluded.source,
			payload_json = excluded.payload_json,
			fetched_at = excluded.fetched_at
	`, rec.Source, rec.PayloadJSON, rec.FetchedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) GetV2CatalogCache(ctx context.Context) (V2CatalogCacheRecord, bool, error) {
	var rec V2CatalogCacheRecord
	var ts string
	err := s.db.QueryRowContext(ctx, `
		SELECT source, payload_json, fetched_at
		FROM v2_catalog_cache
		WHERE id = 1
	`).Scan(&rec.Source, &rec.PayloadJSON, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return V2CatalogCacheRecord{}, false, nil
	}
	if err != nil {
		return V2CatalogCacheRecord{}, false, err
	}
	rec.FetchedAt = parseTimeRFC3339(ts)
	return rec, true, nil
}

func (s *Store) GetV2RouterSettings(ctx context.Context) (V2RouterSettings, error) {
	var r V2RouterSettings
	var ts string
	err := s.db.QueryRowContext(ctx, `
		SELECT slot_count, standby_mode, shared_standby_size, pool_capacity,
		       max_session_age_min, healthy_interval_sec, degraded_interval_sec, fail_threshold, cooldown_base_min,
		       max_idle_noise_kbps, traffic_quota_gb, traffic_billing_mode, traffic_reset_day,
		       vps_api_provider, vps_api_username, vps_api_public_key, vps_api_private_key, vps_api_server_id,
		       updated_at
		FROM v2_router_settings WHERE id = 1
	`).Scan(&r.SlotCount, &r.StandbyMode, &r.SharedStandbySize, &r.PoolCapacity,
		&r.MaxSessionAgeMin, &r.HealthyIntervalSec, &r.DegradedIntervalSec, &r.FailThreshold, &r.CooldownBaseMin,
		&r.MaxIdleNoiseKBps, &r.TrafficQuotaGB, &r.TrafficBillingMode, &r.TrafficResetDay,
		&r.VPSAPIProvider, &r.VPSAPIUsername, &r.VPSAPIPublicKey, &r.VPSAPIPrivateKey, &r.VPSAPIServerID,
		&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return V2RouterSettings{
			SlotCount:           4,
			StandbyMode:         "shared",
			SharedStandbySize:   2,
			PoolCapacity:        72,
			MaxSessionAgeMin:    45,
			HealthyIntervalSec:  90,
			DegradedIntervalSec: 20,
			FailThreshold:       2,
			CooldownBaseMin:     15,
			MaxIdleNoiseKBps:    35,
			TrafficQuotaGB:      500,
			TrafficBillingMode:  "bidirectional",
			TrafficResetDay:     1,
		}, nil
	}
	if err != nil {
		return V2RouterSettings{}, err
	}
	if r.MaxSessionAgeMin <= 0 {
		r.MaxSessionAgeMin = 45
	}
	if r.HealthyIntervalSec <= 0 {
		r.HealthyIntervalSec = 90
	}
	if r.DegradedIntervalSec <= 0 {
		r.DegradedIntervalSec = 20
	}
	if r.FailThreshold <= 0 {
		r.FailThreshold = 2
	}
	if r.CooldownBaseMin <= 0 {
		r.CooldownBaseMin = 15
	}
	if r.MaxIdleNoiseKBps <= 0 {
		r.MaxIdleNoiseKBps = 35
	}
	if r.TrafficQuotaGB < 0 {
		r.TrafficQuotaGB = 500
	}
	if r.TrafficBillingMode != "outbound" && r.TrafficBillingMode != "bidirectional" {
		r.TrafficBillingMode = "bidirectional"
	}
	if r.TrafficResetDay < 1 || r.TrafficResetDay > 28 {
		r.TrafficResetDay = 1
	}
	r.UpdatedAt = parseTimeRFC3339(ts)
	return r, nil
}

func (s *Store) SaveV2RouterSettings(ctx context.Context, cfg V2RouterSettings) error {
	if cfg.UpdatedAt.IsZero() {
		cfg.UpdatedAt = time.Now().UTC()
	}
	if cfg.MaxSessionAgeMin <= 0 {
		cfg.MaxSessionAgeMin = 45
	}
	if cfg.HealthyIntervalSec <= 0 {
		cfg.HealthyIntervalSec = 90
	}
	if cfg.DegradedIntervalSec <= 0 {
		cfg.DegradedIntervalSec = 20
	}
	if cfg.FailThreshold <= 0 {
		cfg.FailThreshold = 2
	}
	if cfg.CooldownBaseMin <= 0 {
		cfg.CooldownBaseMin = 15
	}
	if cfg.MaxIdleNoiseKBps <= 0 {
		cfg.MaxIdleNoiseKBps = 35
	}
	if cfg.TrafficQuotaGB < 0 {
		cfg.TrafficQuotaGB = 0
	}
	if cfg.TrafficBillingMode != "outbound" && cfg.TrafficBillingMode != "bidirectional" {
		cfg.TrafficBillingMode = "bidirectional"
	}
	if cfg.TrafficResetDay < 1 || cfg.TrafficResetDay > 28 {
		cfg.TrafficResetDay = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_router_settings (
			id, slot_count, standby_mode, shared_standby_size, pool_capacity,
			max_session_age_min, healthy_interval_sec, degraded_interval_sec, fail_threshold, cooldown_base_min,
			max_idle_noise_kbps, traffic_quota_gb, traffic_billing_mode, traffic_reset_day,
			vps_api_provider, vps_api_username, vps_api_public_key, vps_api_private_key, vps_api_server_id,
			updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			slot_count = excluded.slot_count,
			standby_mode = excluded.standby_mode,
			shared_standby_size = excluded.shared_standby_size,
			pool_capacity = excluded.pool_capacity,
			max_session_age_min = excluded.max_session_age_min,
			healthy_interval_sec = excluded.healthy_interval_sec,
			degraded_interval_sec = excluded.degraded_interval_sec,
			fail_threshold = excluded.fail_threshold,
			cooldown_base_min = excluded.cooldown_base_min,
			max_idle_noise_kbps = excluded.max_idle_noise_kbps,
			traffic_quota_gb = excluded.traffic_quota_gb,
			traffic_billing_mode = excluded.traffic_billing_mode,
			traffic_reset_day = excluded.traffic_reset_day,
			vps_api_provider = excluded.vps_api_provider,
			vps_api_username = excluded.vps_api_username,
			vps_api_public_key = excluded.vps_api_public_key,
			vps_api_private_key = excluded.vps_api_private_key,
			vps_api_server_id = excluded.vps_api_server_id,
			updated_at = excluded.updated_at
	`, cfg.SlotCount, cfg.StandbyMode, cfg.SharedStandbySize, cfg.PoolCapacity,
		cfg.MaxSessionAgeMin, cfg.HealthyIntervalSec, cfg.DegradedIntervalSec, cfg.FailThreshold, cfg.CooldownBaseMin,
		cfg.MaxIdleNoiseKBps, cfg.TrafficQuotaGB, cfg.TrafficBillingMode, cfg.TrafficResetDay,
		cfg.VPSAPIProvider, cfg.VPSAPIUsername, cfg.VPSAPIPublicKey, cfg.VPSAPIPrivateKey, cfg.VPSAPIServerID,
		cfg.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) AddV2HostTrafficDelta(ctx context.Context, day string, deltaRX, deltaTX int64, now time.Time) error {
	if day == "" || (deltaRX <= 0 && deltaTX <= 0) {
		return nil
	}
	if deltaRX < 0 {
		deltaRX = 0
	}
	if deltaTX < 0 {
		deltaTX = 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO v2_host_traffic_daily (day, rx_bytes, tx_bytes, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(day) DO UPDATE SET
			rx_bytes = v2_host_traffic_daily.rx_bytes + excluded.rx_bytes,
			tx_bytes = v2_host_traffic_daily.tx_bytes + excluded.tx_bytes,
			updated_at = excluded.updated_at
	`, day, deltaRX, deltaTX, now.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) ListV2HostTrafficSince(ctx context.Context, sinceDay string) ([]V2HostTrafficDay, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT day, rx_bytes, tx_bytes, updated_at
		FROM v2_host_traffic_daily
		WHERE day >= ?
		ORDER BY day ASC
	`, sinceDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []V2HostTrafficDay
	for rows.Next() {
		var r V2HostTrafficDay
		var ts string
		if err := rows.Scan(&r.Day, &r.RXBytes, &r.TXBytes, &ts); err != nil {
			return nil, err
		}
		r.UpdatedAt = parseTimeRFC3339(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) PruneV2HostTrafficBefore(ctx context.Context, beforeDay string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM v2_host_traffic_daily WHERE day < ?`, beforeDay)
	return err
}
