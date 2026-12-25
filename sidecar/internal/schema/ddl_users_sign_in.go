package schema

// A recognized browser has its own login budget. Store only SHA-256 digests.
const ddlUsersSignIn = `
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.users
    ADD COLUMN IF NOT EXISTS known_clients jsonb NOT NULL DEFAULT '[]';
`
