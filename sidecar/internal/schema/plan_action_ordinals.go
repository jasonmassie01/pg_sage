package schema

// Nullable with no default. A prior decision covers exactly what it did
// before this migration. Older readers see step mode and grant no new actions.
const ddlPlanActionOrdinals = `
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.plan_approval
    ADD COLUMN IF NOT EXISTS action_ordinals integer[]
        CHECK (action_ordinals IS NULL OR (
            mode = 'step' AND cardinality(action_ordinals) BETWEEN 1 AND 50
            AND array_ndims(action_ordinals) = 1
            AND array_position(action_ordinals, NULL) IS NULL
            AND 1 <= ALL(action_ordinals) AND 50 >= ALL(action_ordinals)
        ));
`
