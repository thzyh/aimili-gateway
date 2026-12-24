-- 016_v2_enhanced_features.sql
-- Adds persisted desired country per slot, SOCKS5H public access policy & allowlist,
-- advanced recovery / anti-aging settings, and GitHub updater configuration.

ALTER TABLE v2_router_settings ADD COLUMN max_session_age_min INTEGER NOT NULL DEFAULT 45;
ALTER TABLE v2_router_settings ADD COLUMN healthy_interval_sec INTEGER NOT NULL DEFAULT 90;
ALTER TABLE v2_router_settings ADD COLUMN degraded_interval_sec INTEGER NOT NULL DEFAULT 20;
ALTER TABLE v2_router_settings ADD COLUMN fail_threshold INTEGER NOT NULL DEFAULT 2;
ALTER TABLE v2_router_settings ADD COLUMN cooldown_base_min INTEGER NOT NULL DEFAULT 15;

ALTER TABLE v2_inbound_slots ADD COLUMN desired_country TEXT NOT NULL DEFAULT '';

ALTER TABLE v2_subscription_config ADD COLUMN socks_public_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE v2_subscription_config ADD COLUMN socks_allowlist TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN github_repo TEXT NOT NULL DEFAULT 'thzyh/aimili-gateway';
ALTER TABLE v2_subscription_config ADD COLUMN github_token TEXT NOT NULL DEFAULT '';
