CREATE TABLE extensions (
  name TEXT PRIMARY KEY,
  spec_json TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
