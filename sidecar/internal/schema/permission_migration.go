package schema

// One authority per registration. Legacy settings are preserved for downgrade.
const ddlPermission = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.permission (
    database_name text PRIMARY KEY CHECK (length(database_name) BETWEEN 1 AND 200
        AND lower(database_name) <> 'all'),
    level text NOT NULL CHECK (level IN ('watch','ask','act')),
    identity text NOT NULL CHECK (length(identity) > 0),
    source text NOT NULL CHECK (source IN ('settings','upgrade','file')),
    notice text NOT NULL DEFAULT '',
    learning_started_at timestamptz NOT NULL DEFAULT now(),
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by text NOT NULL DEFAULT 'pg_sage'
);
`
