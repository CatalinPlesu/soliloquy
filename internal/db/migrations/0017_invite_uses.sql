-- Multi-use invite links.
--
-- An invite now admits max_uses signups (1 by default, which is what every
-- link was before this migration) and counts redemptions in use_count.
-- invite_uses records each redemption, so a link can show who used it while
-- admitting more than one person. The old used_at and used_by columns could
-- only describe one redemption, so they move into invite_uses and are dropped
-- here: use_count and invite_uses are the one source of truth.
--
-- revoked_at is set when a link with uses is revoked, or when its creator is
-- disabled or deleted. Closing a link this way, instead of moving its expiry,
-- means a signup that was already waiting for the database can still be
-- refused by comparing against the claim's own clock: the claim is refused
-- whenever revoked_at is set, whatever timestamp it carries.
--
-- The table is rebuilt instead of altered in place, the same way 0014 rebuilt
-- notifications. Token is the primary key and appears in signup URLs, so every
-- row keeps its token. The redemption rows are copied into a temporary table
-- first, because invite_uses is created after the rebuild.

CREATE TEMP TABLE invites_used AS
SELECT token, used_by, used_at FROM invites WHERE used_at IS NOT NULL;

CREATE TABLE invites_new (
    token      TEXT PRIMARY KEY,
    created_by INTEGER REFERENCES users(id) ON DELETE CASCADE,
    is_admin   INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1)),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    max_uses   INTEGER NOT NULL DEFAULT 1,
    use_count  INTEGER NOT NULL DEFAULT 0,
    revoked_at INTEGER
);

INSERT INTO invites_new (token, created_by, is_admin, created_at, expires_at, use_count)
SELECT token, created_by, is_admin, created_at, expires_at,
    CASE WHEN used_at IS NOT NULL THEN 1 ELSE 0 END
FROM invites;

DROP TABLE invites;
ALTER TABLE invites_new RENAME TO invites;

CREATE INDEX invites_created_by_idx ON invites(created_by);
CREATE INDEX invites_expires_at_idx ON invites(expires_at);

-- user_id has no ON DELETE CASCADE on purpose: this table is the record of
-- who joined through a link, and accounts are soft-deleted so that it stays.
CREATE TABLE invite_uses (
    token   TEXT NOT NULL REFERENCES invites(token) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id),
    used_at INTEGER NOT NULL,
    PRIMARY KEY (token, user_id)
);

-- Every invite that was used had exactly one redemption.
INSERT INTO invite_uses (token, user_id, used_at)
SELECT token, used_by, used_at FROM invites_used;

DROP TABLE invites_used;
