CREATE TABLE IF NOT EXISTS mem_chunk_cursors (
  session_id TEXT PRIMARY KEY,
  cursor INTEGER NOT NULL DEFAULT 0
);
