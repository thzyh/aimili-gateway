ALTER TABLE v2_ip_enrich_cache ADD COLUMN region TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_ip_enrich_cache ADD COLUMN city TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_home_history ADD COLUMN region TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_home_history ADD COLUMN city TEXT NOT NULL DEFAULT '';
DELETE FROM v2_ip_enrich_cache WHERE region = '' AND city = '';
