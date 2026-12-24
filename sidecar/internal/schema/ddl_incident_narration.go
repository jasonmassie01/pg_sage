package schema

// A separately validated model summary can arrive after the first page.
// Keep it across sightings that replace the causal chain.
const ddlIncidentNarration = `
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.incidents ADD COLUMN IF NOT EXISTS narration jsonb;
`
