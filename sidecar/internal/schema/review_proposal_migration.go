package schema

// A review receipt can own at most one immutable proposal. The canonical
// status, human decision and outcome stay with the ordinary plan.
const ddlReviewProposal = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.review_proposal (
 -- Preserve the approval binding even if the originating investigation is lost.
 run_id bigint PRIMARY KEY CHECK (run_id > 0),
 plan_id bigint NOT NULL UNIQUE REFERENCES sage.plan(id) ON DELETE CASCADE,
 database_name text NOT NULL CHECK (length(database_name) BETWEEN 1 AND 63),
 physical_database text NOT NULL,
 database_oid oid NOT NULL,
 revision text NOT NULL CHECK (revision ~ '^[0-9a-f]{64}$'),
 binding_hash text NOT NULL CHECK (binding_hash ~ '^[0-9a-f]{64}$'),
 plan_hash text NOT NULL CHECK (plan_hash ~ '^[0-9a-f]{64}$'),
 finding_id bigint NOT NULL CHECK (finding_id > 0),
 expires_at timestamptz NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS review_proposal_finding ON sage.review_proposal(finding_id);
CREATE INDEX IF NOT EXISTS review_proposal_expiry ON sage.review_proposal(expires_at);
`
