-- Add observed session lifetime (EMA) and measured speed cache to residential history
-- for three-layer quality scoring (official CSV + local lifetime + on-demand speedtest).
ALTER TABLE v2_home_history ADD COLUMN avg_life_seconds REAL NOT NULL DEFAULT 0;
ALTER TABLE v2_home_history ADD COLUMN life_samples INTEGER NOT NULL DEFAULT 0;
ALTER TABLE v2_home_history ADD COLUMN measured_download_mbps REAL NOT NULL DEFAULT 0;
ALTER TABLE v2_home_history ADD COLUMN measured_speed_at TEXT NOT NULL DEFAULT '';
