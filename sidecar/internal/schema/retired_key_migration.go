package schema

// Public keys are written while the matching signing key is still usable.
// Keep its existing single-row table compatible with the prior release.
// NULL retired_at denotes the current public verification key.
const ddlRetiredKey = `
CREATE TABLE IF NOT EXISTS sage.retired_key (
    key_id     text PRIMARY KEY,
    purpose    text NOT NULL CHECK (purpose IN ('evidence', 'workload_hash')),
    public_key text,
    retired_at timestamptz,
    retired_by text NOT NULL DEFAULT '',
    reason     text NOT NULL DEFAULT ''
);`
