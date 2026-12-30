CREATE INDEX IF NOT EXISTS idx_facts_peer ON mem_facts(channel_id, scope, peer_id, status);
