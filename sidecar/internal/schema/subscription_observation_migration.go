package schema

// One acknowledged measurement per local OID. Names, connection data
// and commands have no place in the restart checkpoint.
const ddlSubscriptionObservation = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.subscription_observation (
    subscription_oid oid PRIMARY KEY,
    apply_count bigint NOT NULL CHECK (apply_count >= 0),
    table_count bigint NOT NULL CHECK (table_count >= 0),
    sequence_count bigint NOT NULL CHECK (sequence_count >= 0),
    stats_reset timestamptz,
    observed_at timestamptz NOT NULL
);
`
