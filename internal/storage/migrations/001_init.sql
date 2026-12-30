CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- 动态配置（管理台修改只写这里；config.yaml 只读基线，见 DESIGN 5.1）
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  channel_id TEXT NOT NULL,
  scope TEXT NOT NULL,
  peer_id TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL DEFAULT '',
  epoch INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(channel_id, scope, peer_id)
);

CREATE TABLE IF NOT EXISTS messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  role TEXT NOT NULL,
  sender_id TEXT NOT NULL DEFAULT '',
  sender_name TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  msg_id TEXT,
  reply_to TEXT,
  meta_json TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, epoch, id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_msgid ON messages(channel_id, msg_id) WHERE msg_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS peer_prefs (
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(channel_id, scope, peer_id)
);

CREATE TABLE IF NOT EXISTS mem_chunks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  seq_start INTEGER NOT NULL, seq_end INTEGER NOT NULL,
  kind TEXT NOT NULL DEFAULT 'transcript',
  text TEXT NOT NULL,
  importance REAL NOT NULL DEFAULT 0,
  vector BLOB, dims INTEGER, embed_model TEXT,
  status TEXT NOT NULL DEFAULT 'active',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunks_peer ON mem_chunks(channel_id, scope, peer_id, status);

CREATE TABLE IF NOT EXISTS mem_facts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  shared INTEGER NOT NULL DEFAULT 0,
  subject TEXT NOT NULL DEFAULT '', predicate TEXT NOT NULL DEFAULT '', object TEXT NOT NULL DEFAULT '',
  statement TEXT NOT NULL,
  confidence REAL NOT NULL DEFAULT 0.5, importance REAL NOT NULL DEFAULT 0.5,
  source_chunk_id INTEGER,
  status TEXT NOT NULL DEFAULT 'active',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS mem_diary (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  day TEXT NOT NULL,
  content TEXT NOT NULL, mood TEXT NOT NULL DEFAULT '', decay REAL NOT NULL DEFAULT 1.0,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS mem_edges (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  src TEXT NOT NULL, rel TEXT NOT NULL, dst TEXT NOT NULL,
  weight REAL NOT NULL DEFAULT 1.0, source_fact_id INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS usage_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL, channel_id TEXT NOT NULL,
  provider TEXT NOT NULL, model TEXT NOT NULL,
  input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
  cached_tokens INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0, error INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS media_ledger (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, url_hash TEXT NOT NULL, path TEXT NOT NULL,
  size INTEGER NOT NULL, mime TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, expires_at INTEGER
);

CREATE TABLE IF NOT EXISTS jobs (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, spec_json TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1, last_run_at INTEGER, next_run_at INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
