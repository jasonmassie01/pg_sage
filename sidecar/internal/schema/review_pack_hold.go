package schema

// A remote history store cannot see the active reviews on a monitored
// database. A bounded FK keeps its exact pack alive through a concurrent
// purge. The pack and its evidence remain immutable.
const ddlReviewPackHold = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.review_pack_hold (
 pack_id bigint PRIMARY KEY REFERENCES sage.workload_packs(id),
 expires_at timestamptz NOT NULL CHECK(isfinite(expires_at))
);
CREATE INDEX IF NOT EXISTS review_pack_hold_expiry
 ON sage.review_pack_hold(expires_at);
`
