-- PDF & Document Watermarking Support
-- Add 'document' asset type and page_count column for document assets.
-- SQLite requires table recreation for CHECK constraint changes.

CREATE TABLE IF NOT EXISTS assets_new (
    id              TEXT PRIMARY KEY,
    account_id      TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    asset_type      TEXT NOT NULL CHECK (asset_type IN ('video', 'image', 'document')),
    original_path   TEXT NOT NULL,
    file_size_bytes INTEGER NOT NULL,
    sha256_original TEXT NOT NULL DEFAULT '',
    mime_type       TEXT NOT NULL,
    duration_secs   REAL,
    resolution_w    INTEGER,
    resolution_h    INTEGER,
    page_count      INTEGER,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

INSERT INTO assets_new (id, account_id, title, description, asset_type, original_path,
    file_size_bytes, sha256_original, mime_type, duration_secs, resolution_w, resolution_h,
    page_count, created_at)
SELECT id, account_id, title, description, asset_type, original_path,
    file_size_bytes, sha256_original, mime_type, duration_secs, resolution_w, resolution_h,
    NULL, created_at
FROM assets;

DROP TABLE assets;
ALTER TABLE assets_new RENAME TO assets;
CREATE INDEX IF NOT EXISTS idx_assets_account ON assets(account_id);
