CREATE TABLE kb_docs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kb_id TEXT NOT NULL DEFAULT 'default',
  title TEXT NOT NULL,
  source_path TEXT NOT NULL DEFAULT '',
  content_hash TEXT NOT NULL DEFAULT '',
  total_chapters INTEGER NOT NULL DEFAULT 0,
  total_chunks INTEGER NOT NULL DEFAULT 0,
  indexed_chunks INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'indexing',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX idx_kb_docs_kb_hash ON kb_docs(kb_id, content_hash);
CREATE INDEX idx_kb_docs_kb_updated ON kb_docs(kb_id, updated_at DESC);

CREATE TABLE kb_chunks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  doc_id INTEGER NOT NULL REFERENCES kb_docs(id) ON DELETE CASCADE,
  kb_id TEXT NOT NULL DEFAULT 'default',
  chapter_num INTEGER NOT NULL DEFAULT 0,
  chapter_title TEXT NOT NULL DEFAULT '',
  chunk_index INTEGER NOT NULL DEFAULT 0,
  text TEXT NOT NULL,
  vector BLOB,
  embed_model TEXT NOT NULL DEFAULT '',
  dims INTEGER,
  created_at INTEGER NOT NULL
);

CREATE INDEX idx_kb_chunks_kb_chapter ON kb_chunks(kb_id, chapter_num);
CREATE INDEX idx_kb_chunks_doc_chunk ON kb_chunks(doc_id, chunk_index);
