-- Branded Download Experience
-- Per-account branding settings for download pages.

ALTER TABLE accounts ADD COLUMN brand_logo_path TEXT;
ALTER TABLE accounts ADD COLUMN brand_color TEXT NOT NULL DEFAULT '#1a1a2e';
ALTER TABLE accounts ADD COLUMN brand_accent TEXT NOT NULL DEFAULT '#4361ee';
ALTER TABLE accounts ADD COLUMN brand_name TEXT;
ALTER TABLE accounts ADD COLUMN brand_footer TEXT NOT NULL DEFAULT 'Powered by DownloadOnce';

-- Per-campaign custom message shown to recipients on download page.
ALTER TABLE campaigns ADD COLUMN campaign_message TEXT;
