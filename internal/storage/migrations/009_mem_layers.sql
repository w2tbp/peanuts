ALTER TABLE mem_diary ADD COLUMN status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE mem_edges ADD COLUMN status TEXT NOT NULL DEFAULT 'active';

CREATE UNIQUE INDEX IF NOT EXISTS idx_mem_diary_peer_day ON mem_diary(channel_id, scope, peer_id, day);
CREATE INDEX IF NOT EXISTS idx_mem_diary_peer_status ON mem_diary(channel_id, scope, peer_id, status, day);
CREATE INDEX IF NOT EXISTS idx_mem_edges_peer_status ON mem_edges(channel_id, scope, peer_id, status);
