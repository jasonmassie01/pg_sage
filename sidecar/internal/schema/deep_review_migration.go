package schema

// No backfill. A historical grade remains a grade. Expiry cancels work
// without deleting telemetry or changing approvals.
const ddlDeepReview = `
CREATE TABLE IF NOT EXISTS sage.review_investigation (
 run_id bigint PRIMARY KEY REFERENCES sage.review_run(id) ON DELETE CASCADE,
 database_name text NOT NULL,
 actor text NOT NULL DEFAULT 'sage-review/v1',
 objective text NOT NULL DEFAULT 'query_regression',
 profile text NOT NULL, model text NOT NULL, prompt text NOT NULL,
 state text NOT NULL CHECK (state IN ('investigating','waiting_observation',
  'concluded','cancelled','expired','failed','inconclusive')),
 owner text NOT NULL, revision bigint NOT NULL DEFAULT 1,
 lease_until timestamptz NOT NULL, deadline timestamptz NOT NULL,
 next_wake timestamptz, remaining_calls integer NOT NULL CHECK(remaining_calls>=0),
 remaining_tokens integer NOT NULL CHECK(remaining_tokens>=0),
 pack_hash text NOT NULL DEFAULT '', reason text NOT NULL DEFAULT '',
 discovery jsonb NOT NULL DEFAULT '{}', report jsonb NOT NULL DEFAULT '{}',
 started_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS review_active_database
 ON sage.review_investigation(database_name)
 WHERE state IN ('investigating','waiting_observation');
CREATE TABLE IF NOT EXISTS sage.review_stage_run (
 run_id bigint REFERENCES sage.review_investigation(run_id) ON DELETE CASCADE,
 stage text NOT NULL, attempt bigint NOT NULL, owner text NOT NULL,
 state text NOT NULL CHECK(state IN ('done','skipped','failed','partial')),
 reason text NOT NULL, output jsonb NOT NULL,
 started_at timestamptz NOT NULL, finished_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(run_id,stage,attempt)
);
CREATE TABLE IF NOT EXISTS sage.review_observation (
 run_id bigint PRIMARY KEY REFERENCES sage.review_investigation(run_id) ON DELETE CASCADE,
 profile text NOT NULL, target text NOT NULL, required_hours integer NOT NULL,
 state text NOT NULL, started_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL, evidence jsonb NOT NULL
);
`
