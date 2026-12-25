ALTER TABLE v2_inbound_slots ADD COLUMN last_node_id TEXT NOT NULL DEFAULT '';
UPDATE v2_router_settings SET fail_threshold = 3 WHERE id = 1 AND fail_threshold = 2;
