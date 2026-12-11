-- Agent tokens, closed threads and pinned comments.
--
-- An agent token gives write access through /mcp, so only its hash is stored,
-- unlike the read-only feed token. NULL means the user has none.
--
-- A closed thread takes no new comments. A pinned comment is also shown above
-- the comment list. Both are controlled by the thread's author.

ALTER TABLE users ADD COLUMN agent_token_hash TEXT;
CREATE UNIQUE INDEX users_agent_token_idx ON users(agent_token_hash);

ALTER TABLE threads ADD COLUMN closed_at INTEGER;
ALTER TABLE comments ADD COLUMN pinned_at INTEGER;
