-- Aimili Gateway v2: persistent candidate pool, 48h residential history, ip-api 6h cache,
-- favorites, shared tiered cooldowns, and v2 router settings.

CREATE TABLE IF NOT EXISTS v2_favorites (
    node_id    TEXT PRIMARY KEY,
    ip         TEXT NOT NULL,
    host_name  TEXT NOT NULL DEFAULT '',
    country    TEXT NOT NULL DEFAULT '',
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS v2_home_history (
    node_id       TEXT PRIMARY KEY,
    ip            TEXT NOT NULL,
    host_name     TEXT NOT NULL DEFAULT '',
    country       TEXT NOT NULL DEFAULT '',
    ovpn_config   TEXT NOT NULL DEFAULT '',
    ovpn_proto    TEXT NOT NULL DEFAULT '',
    ovpn_port     INTEGER NOT NULL DEFAULT 0,
    se_port       INTEGER NOT NULL DEFAULT 0,
    is_home       INTEGER NOT NULL DEFAULT 0,
    recent_checks INTEGER NOT NULL DEFAULT 0,
    recent_ok     INTEGER NOT NULL DEFAULT 0,
    last_two_ok   INTEGER NOT NULL DEFAULT 0,
    avg_ttfb_ms   INTEGER NOT NULL DEFAULT 0,
    last_seen_at  TEXT NOT NULL,
    last_ok_at    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS v2_ip_enrich_cache (
    ip           TEXT PRIMARY KEY,
    country_code TEXT NOT NULL DEFAULT '',
    isp          TEXT NOT NULL DEFAULT '',
    org          TEXT NOT NULL DEFAULT '',
    hosting      INTEGER NOT NULL DEFAULT 0,
    proxy        INTEGER NOT NULL DEFAULT 0,
    mobile       INTEGER NOT NULL DEFAULT 0,
    fetched_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS v2_node_cooldowns (
    node_id        TEXT PRIMARY KEY,
    fail_count     INTEGER NOT NULL DEFAULT 0,
    cooldown_until TEXT NOT NULL,
    last_reason    TEXT NOT NULL DEFAULT '',
    updated_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS v2_router_settings (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    slot_count          INTEGER NOT NULL DEFAULT 4,
    standby_mode        TEXT NOT NULL DEFAULT 'shared',
    shared_standby_size INTEGER NOT NULL DEFAULT 2,
    pool_capacity       INTEGER NOT NULL DEFAULT 72,
    updated_at          TEXT NOT NULL
);
