-- 017_v2_cf_cdn.sql
-- Adds Cloudflare CDN (VLESS+WS+TLS+CleanIP) and Hysteria2 bandwidth tuning fields.

ALTER TABLE v2_subscription_config ADD COLUMN cf_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE v2_subscription_config ADD COLUMN cf_domain TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN cf_clean_ip TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN hy2_up_mbps INTEGER NOT NULL DEFAULT 100;
ALTER TABLE v2_subscription_config ADD COLUMN hy2_down_mbps INTEGER NOT NULL DEFAULT 100;
