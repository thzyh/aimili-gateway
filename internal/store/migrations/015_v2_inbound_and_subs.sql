-- Aimili Gateway v2: persistent inbound slot identities (UUID / REALITY keys / ports)
-- and native multi-client subscription + ACME TLS settings.

CREATE TABLE IF NOT EXISTS v2_inbound_slots (
    slot_id             TEXT PRIMARY KEY,
    protocol            TEXT NOT NULL DEFAULT 'vless_reality',
    public_port         INTEGER NOT NULL,
    socks_port          INTEGER NOT NULL DEFAULT 0,
    uuid                TEXT NOT NULL,
    hy2_password        TEXT NOT NULL,
    reality_private_key TEXT NOT NULL,
    reality_public_key  TEXT NOT NULL,
    reality_short_id    TEXT NOT NULL,
    reality_sni         TEXT NOT NULL DEFAULT 'www.microsoft.com',
    enabled             INTEGER NOT NULL DEFAULT 1,
    updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS v2_subscription_config (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    token       TEXT NOT NULL,
    public_host TEXT NOT NULL DEFAULT '',
    domain      TEXT NOT NULL DEFAULT '',
    socks_user  TEXT NOT NULL DEFAULT '',
    socks_pass  TEXT NOT NULL DEFAULT '',
    updated_at  TEXT NOT NULL
);
