package schema

// Retain one observation per rule. Newer unsuccessful cycles supersede
// previous successes, even when a late writer finishes out of order.
const ddlReviewReceipts = `
CREATE TABLE IF NOT EXISTS sage.review_producer_receipt (
 database_name text NOT NULL,
 category text NOT NULL,
 version text NOT NULL,
 state text NOT NULL CHECK (state IN ('success','disabled','partial','failed','unavailable')),
 started_at timestamptz NOT NULL,
 finished_at timestamptz NOT NULL,
 expires_at timestamptz NOT NULL,
 uncovered integer NOT NULL CHECK (uncovered >= 0),
 PRIMARY KEY (database_name,category)
);
`
