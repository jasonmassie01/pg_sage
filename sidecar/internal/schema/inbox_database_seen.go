package schema

// A fleet registration has one slot per user. Standalone has no registration
// row, so NULL occupies slot zero. Deleting either owner removes its bookmarks.
const ddlInboxDatabaseSeen = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.inbox_database_seen (
    user_id       int NOT NULL REFERENCES sage.users(id) ON DELETE CASCADE,
    database_id   int REFERENCES sage.databases(id) ON DELETE CASCADE CHECK (database_id > 0),
    slot          int GENERATED ALWAYS AS (coalesce(database_id, 0)) STORED,
    identity_hash bytea NOT NULL CHECK (octet_length(identity_hash) = 32),
    seen_at       timestamptz NOT NULL CHECK (isfinite(seen_at)),
    PRIMARY KEY (user_id, slot)
);
CREATE INDEX IF NOT EXISTS inbox_database_seen_member_idx
    ON sage.inbox_database_seen (database_id) WHERE database_id IS NOT NULL;
`
