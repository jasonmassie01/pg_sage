package schema

// An unapproved SSO request never receives a session. On creation it also
// gets disabled_at, so a previous release continues to deny it.
const ddlUsersPending = `
ALTER TABLE sage.users ADD COLUMN IF NOT EXISTS pending_since timestamptz;`
