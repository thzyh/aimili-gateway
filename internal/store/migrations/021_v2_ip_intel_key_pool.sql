CREATE TABLE IF NOT EXISTS v2_ip_intel_keys (
    id TEXT PRIMARY KEY,
    provider TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    api_key TEXT NOT NULL,
    quota_limit INTEGER NOT NULL DEFAULT 1000,
    quota_period TEXT NOT NULL DEFAULT 'daily',
    period_key TEXT NOT NULL DEFAULT '',
    used_count INTEGER NOT NULL DEFAULT 0,
    remote_remaining INTEGER NOT NULL DEFAULT -1,
    exhausted_until TEXT NOT NULL DEFAULT '',
    last_status TEXT NOT NULL DEFAULT 'untested',
    last_error TEXT NOT NULL DEFAULT '',
    last_used_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_v2_ip_intel_keys_provider ON v2_ip_intel_keys(provider, created_at);
