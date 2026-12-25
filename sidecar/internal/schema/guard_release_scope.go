package schema

// Existing approvals retain their history. A legacy pending request has no
// registration proof, so the next release must start a fresh review.
const ddlGuardReleaseScope = `
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.guard_unfreeze_requests
    ADD COLUMN IF NOT EXISTS review_scope bytea;
`
