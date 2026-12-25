package schema

const ddlAskBuiltinStatus = `
SET LOCAL lock_timeout='5s';
ALTER TABLE sage.ask_messages DROP CONSTRAINT IF EXISTS ask_messages_status_check;
ALTER TABLE sage.ask_messages ADD CONSTRAINT ask_messages_status_check
 CHECK (status IN ('answered','answered_by_checks','not_observed',
  'budget_exhausted','llm_unavailable','incomplete')) NOT VALID;
`
