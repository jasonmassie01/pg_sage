package schema

// These tables live in each monitored database. The database OID prevents
// a restored catalog from being attributed to another fleet registration.
const ddlCopySeen = `
SET LOCAL lock_timeout='5s';
CREATE TABLE IF NOT EXISTS sage.copy_coverage(
 db_name text PRIMARY KEY DEFAULT current_database(), db_oid oid NOT NULL,
 first_seen timestamptz NOT NULL,
 last_seen timestamptz NOT NULL,
 provider text NOT NULL
);
CREATE TABLE IF NOT EXISTS sage.copy_seen(
 db_name text NOT NULL DEFAULT current_database(),
 kind text NOT NULL CHECK(kind IN ('standby','reader','logical')),
 name text NOT NULL CHECK(length(name) BETWEEN 1 AND 128),
 addr text NOT NULL CHECK(length(addr) BETWEEN 1 AND 64),
 first_seen timestamptz NOT NULL,
 last_seen timestamptz NOT NULL,
 known boolean NOT NULL DEFAULT false,
 gone boolean NOT NULL DEFAULT false,
 returned_at timestamptz,
 lagging boolean NOT NULL DEFAULT false,
 lag_seconds double precision NOT NULL DEFAULT -1,
 retired_at timestamptz,
 retired_by text NOT NULL DEFAULT '',
 PRIMARY KEY(db_name,kind,name,addr)
);
CREATE TABLE IF NOT EXISTS sage.copy_retirements(
 db_name text NOT NULL DEFAULT current_database(),
 kind text NOT NULL, name text NOT NULL, addr text NOT NULL,
 last_seen timestamptz NOT NULL, retired_at timestamptz NOT NULL,
 actor text NOT NULL
);
`
