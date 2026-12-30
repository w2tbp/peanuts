CREATE UNIQUE INDEX IF NOT EXISTS idx_media_channel_hash ON media_ledger(channel_id, url_hash);
CREATE INDEX IF NOT EXISTS idx_media_expires ON media_ledger(expires_at);
