CREATE TABLE IF NOT EXISTS peer_state (
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  last_user_at INTEGER, last_bot_at INTEGER, last_goodnight_at INTEGER,
  last_proactive_at INTEGER, silent_until INTEGER,
  rhythm TEXT NOT NULL DEFAULT 'normal', updated_at INTEGER NOT NULL,
  PRIMARY KEY(channel_id, scope, peer_id)
);

CREATE TABLE IF NOT EXISTS proactive_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  opportunity TEXT NOT NULL DEFAULT '', spoke INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_proactive_log_peer ON proactive_log(channel_id, scope, peer_id, created_at);
