-- Migration 025: Optional official VPS provider traffic API integration (e.g. Evoxt /listserver)
-- for exact billing-aligned used/remaining monthly bandwidth display.

ALTER TABLE v2_router_settings ADD COLUMN vps_api_provider TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_router_settings ADD COLUMN vps_api_username TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_router_settings ADD COLUMN vps_api_public_key TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_router_settings ADD COLUMN vps_api_private_key TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_router_settings ADD COLUMN vps_api_server_id TEXT NOT NULL DEFAULT '';
