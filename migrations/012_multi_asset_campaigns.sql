-- Multi-Asset Campaigns
-- Transforms campaigns from single-asset to multi-asset.
-- Each campaign can contain 1-N assets via the campaign_assets join table.

-- New join table: campaign_assets
CREATE TABLE IF NOT EXISTS campaign_assets (
    id          TEXT PRIMARY KEY,
    campaign_id TEXT NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
    asset_id    TEXT NOT NULL REFERENCES assets(id),
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(campaign_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_campaign_assets_campaign ON campaign_assets(campaign_id);

-- Migrate existing data: move campaigns.asset_id to campaign_assets
INSERT OR IGNORE INTO campaign_assets (id, campaign_id, asset_id, sort_order)
SELECT lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' ||
       substr(hex(randomblob(2)),2) || '-' ||
       substr('89ab', abs(random()) % 4 + 1, 1) ||
       substr(hex(randomblob(2)),2) || '-' || hex(randomblob(6))),
       id, asset_id, 0
FROM campaigns
WHERE asset_id IS NOT NULL AND asset_id != '';

-- Add asset_id column to jobs table to track which asset a watermark job is for.
-- For existing jobs, we backfill from campaigns.asset_id.
ALTER TABLE jobs ADD COLUMN asset_id TEXT;

UPDATE jobs SET asset_id = (
    SELECT c.asset_id FROM campaigns c WHERE c.id = jobs.campaign_id
) WHERE asset_id IS NULL AND campaign_id IS NOT NULL;
