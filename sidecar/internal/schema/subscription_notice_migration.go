package schema

// Metadata only. A committed transition survives downtime of the routing
// store and does not need a new counter delta to be noticed after restart.
const ddlSubscriptionNotice = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.subscription_notice (
    id bigserial PRIMARY KEY,
    database_name text NOT NULL,
    category text NOT NULL CHECK (category IN ('subscription_errors','subscription_lag')),
    object_identifier text NOT NULL,
    finding_id bigint NOT NULL,
    finding_created_at timestamptz NOT NULL,
    closing boolean NOT NULL,
    retired boolean NOT NULL DEFAULT false CHECK (NOT retired OR closing),
    title text NOT NULL,
    severity text NOT NULL,
    available_at timestamptz NOT NULL DEFAULT now(),
    attempt bigint NOT NULL DEFAULT 0,
    accepted_channels integer[] NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS subscription_notice_order ON sage.subscription_notice
    (database_name, category, object_identifier, id);
`

// Use the existing leased queue for neutral upgrade closures. Upgrade
// openings are still handled by the ordinary finding dispatcher.
const ddlUpgradeRetirementNotice = `
SET LOCAL lock_timeout = '1s';
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_constraint
     WHERE conrelid='sage.subscription_notice'::regclass
       AND conname='subscription_notice_kind_v2') THEN
  ALTER TABLE sage.subscription_notice
   DROP CONSTRAINT subscription_notice_category_check,
   ADD CONSTRAINT subscription_notice_kind_v2 CHECK (
     category IN ('subscription_errors','subscription_lag')
     OR (category='upgrade_readiness' AND closing AND retired));
 END IF;
END $$;
`
