-- 018_v2_catalog_cache.sql
-- Persists the last successfully fetched upstream VPN Gate catalog so service restarts
-- and transient upstream timeouts never reset official country counts or starve replenishment.

CREATE TABLE IF NOT EXISTS v2_catalog_cache (
    id           INTEGER PRIMARY KEY CHECK (id = 1),
    source       TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '[]',
    fetched_at   TEXT NOT NULL
);
