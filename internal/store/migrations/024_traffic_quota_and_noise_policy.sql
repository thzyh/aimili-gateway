-- Migration 024: Configurable idle broadcast noise threshold, VPS traffic quota settings,
-- and persistent daily host NIC traffic accounting (survives service restarts and reboots).

ALTER TABLE v2_router_settings ADD COLUMN max_idle_noise_kbps INTEGER NOT NULL DEFAULT 35;
ALTER TABLE v2_router_settings ADD COLUMN traffic_quota_gb INTEGER NOT NULL DEFAULT 500;
ALTER TABLE v2_router_settings ADD COLUMN traffic_billing_mode TEXT NOT NULL DEFAULT 'bidirectional';
ALTER TABLE v2_router_settings ADD COLUMN traffic_reset_day INTEGER NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS v2_host_traffic_daily (
    day        TEXT PRIMARY KEY,
    rx_bytes   INTEGER NOT NULL DEFAULT 0,
    tx_bytes   INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);
