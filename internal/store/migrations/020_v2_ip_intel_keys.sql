ALTER TABLE v2_subscription_config ADD COLUMN ipapi_is_key TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN proxycheck_key TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN scamalytics_user TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN scamalytics_key TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_subscription_config ADD COLUMN ip2location_key TEXT NOT NULL DEFAULT '';
