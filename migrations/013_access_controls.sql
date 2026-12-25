-- Download Access Controls
-- Per-campaign access controls: password protection, IP allowlisting,
-- time-window access, and email verification (OTP).

ALTER TABLE campaigns ADD COLUMN download_password_hash TEXT;
ALTER TABLE campaigns ADD COLUMN ip_allowlist TEXT;         -- JSON array of CIDR strings
ALTER TABLE campaigns ADD COLUMN access_start TEXT;         -- ISO 8601 datetime
ALTER TABLE campaigns ADD COLUMN access_end TEXT;           -- ISO 8601 datetime
ALTER TABLE campaigns ADD COLUMN require_email_verify INTEGER NOT NULL DEFAULT 0;

-- OTP tracking for email verification
CREATE TABLE IF NOT EXISTS download_otps (
    id          TEXT PRIMARY KEY,
    token_id    TEXT NOT NULL REFERENCES download_tokens(id) ON DELETE CASCADE,
    code_hash   TEXT NOT NULL,
    email       TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    expires_at  TEXT NOT NULL,
    used_at     TEXT
);
CREATE INDEX IF NOT EXISTS idx_download_otps_token ON download_otps(token_id);

-- Extend download_events with event type for audit logging
ALTER TABLE download_events ADD COLUMN event_type TEXT NOT NULL DEFAULT 'download';
