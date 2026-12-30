CREATE VIRTUAL TABLE mem_chunks_fts USING fts5(
  text, content='mem_chunks', content_rowid='id', tokenize='trigram'
);

CREATE TRIGGER mem_chunks_ai AFTER INSERT ON mem_chunks BEGIN
  INSERT INTO mem_chunks_fts(rowid, text) VALUES (new.id, new.text);
END;

CREATE TRIGGER mem_chunks_ad AFTER DELETE ON mem_chunks BEGIN
  INSERT INTO mem_chunks_fts(mem_chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;

CREATE TRIGGER mem_chunks_au AFTER UPDATE ON mem_chunks BEGIN
  INSERT INTO mem_chunks_fts(mem_chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
  INSERT INTO mem_chunks_fts(rowid, text) VALUES (new.id, new.text);
END;
