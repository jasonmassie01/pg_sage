package schema

// One timestamp and revision per monitored database protect decisions made
// from empty, unchanged or incomplete subscription inventories.
const ddlSubscriptionInventory = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.subscription_inventory (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    observed_at timestamptz NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0)
);
`

// NULL on an existing inventory means we have not measured its source time.
const ddlSubscriptionReadAt = `
SET LOCAL lock_timeout = '5s';
ALTER TABLE sage.subscription_inventory ADD COLUMN IF NOT EXISTS read_at timestamptz;
`
