package schema

// Retain source history. Never re-label earlier declarations as agent input.
const ddlFactsAgentSource = `
DO $$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint
  WHERE conrelid='sage.facts'::regclass AND conname='facts_source_check'
  AND position('''agent''' in pg_get_constraintdef(oid)) > 0) THEN
  ALTER TABLE sage.facts DROP CONSTRAINT IF EXISTS facts_source_check;
  ALTER TABLE sage.facts ADD CONSTRAINT facts_source_check
   CHECK (source IN ('model','operator','detector','agent'));
 END IF;
END $$;`
