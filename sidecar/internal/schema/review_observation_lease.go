package schema

// Existing grades and completed reviews are untouched. Legacy active reviews
// without a physical target binding cannot be resumed by a new leader.
const ddlReviewObservationLease = `
SET LOCAL lock_timeout = '5s';
ALTER TABLE sage.review_investigation
 ADD COLUMN IF NOT EXISTS physical_database text,
 ADD COLUMN IF NOT EXISTS database_oid oid,
 ADD COLUMN IF NOT EXISTS reviewer_oid oid,
 ADD COLUMN IF NOT EXISTS history_id bigint;
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_catalog.pg_constraint
   WHERE conrelid='sage.review_investigation'::regclass
    AND conname='review_investigation_state_v2') THEN
  ALTER TABLE sage.review_investigation
   DROP CONSTRAINT IF EXISTS review_investigation_state_check,
   ADD CONSTRAINT review_investigation_state_v2 CHECK(state IN (
    'queued','investigating','waiting_observation','waiting_operator','concluded',
    'cancelled','expired','failed','inconclusive'));
  DROP INDEX IF EXISTS sage.review_active_database;
  CREATE UNIQUE INDEX review_active_database ON sage.review_investigation(database_name)
   WHERE state IN ('queued','investigating','waiting_observation','waiting_operator');
 END IF;
END $$;
CREATE TABLE IF NOT EXISTS sage.review_collection (
 origin_run_id bigint PRIMARY KEY REFERENCES sage.review_investigation(run_id) ON DELETE CASCADE,
 database_name text NOT NULL,
 profile text NOT NULL CHECK(profile='review_telemetry_v1'),
 target text NOT NULL CHECK(target='query_regression'),
 source text NOT NULL DEFAULT 'sage.query_rollup_hourly' CHECK(source='sage.query_rollup_hourly'),
 policy text NOT NULL DEFAULT 'existing_rollups_only' CHECK(policy='existing_rollups_only'),
 additional_samples integer NOT NULL DEFAULT 0 CHECK(additional_samples=0),
 required_hours smallint NOT NULL DEFAULT 2 CHECK(required_hours=2),
 observed_hours smallint NOT NULL DEFAULT 0 CHECK(observed_hours BETWEEN 0 AND 2),
 observed_until timestamptz,
 started_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 state text NOT NULL DEFAULT 'collecting'
  CHECK(state IN ('collecting','complete','expired','cancelled')),
 CHECK(expires_at >= started_at AND expires_at <= started_at + interval '90 days'),
 CHECK((observed_hours=0)=(observed_until IS NULL)),
 CHECK((state='complete')=(observed_hours=2))
);
CREATE UNIQUE INDEX IF NOT EXISTS review_collecting
 ON sage.review_collection(database_name,profile,target) WHERE state='collecting';
ALTER TABLE sage.review_observation
 ADD COLUMN IF NOT EXISTS collection_id bigint
  REFERENCES sage.review_collection(origin_run_id) ON DELETE SET NULL,
 ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS review_observation_collection
 ON sage.review_observation(collection_id);
`
