package schema

// Bootstrapping every monitored schema creates an empty table. Only the
// selected login database receives a row, before the first admin is created.
const ddlControlIdentity = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.control_identity (
    id integer PRIMARY KEY CHECK (id=1),
    install_id uuid NOT NULL DEFAULT gen_random_uuid(),
    created_at timestamptz NOT NULL DEFAULT now(),
    created_by text NOT NULL,
    page_only_at timestamptz
);
`
