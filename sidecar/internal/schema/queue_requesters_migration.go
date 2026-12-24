package schema

// One proposal can have multiple requesters. The queue keeps its original
// principal for execution and every requester keeps a distinct read receipt.
// Token and principal identities can reside in a separate control database.
const ddlQueueRequesters = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.queue_requester (
    queue_id         integer NOT NULL REFERENCES sage.action_queue(id) ON DELETE CASCADE,
    actor            text NOT NULL CHECK (length(btrim(actor)) BETWEEN 1 AND 200),
    principal_id     text NOT NULL DEFAULT '',
    transport        text NOT NULL CHECK (transport IN ('mcp', 'http', 'system')),
    database_name    text NOT NULL CHECK (length(database_name) BETWEEN 1 AND 63),
    investigation_id uuid NOT NULL,
    proposal_id      uuid NOT NULL,
    requested_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (queue_id, actor, principal_id, transport)
);
CREATE INDEX IF NOT EXISTS idx_queue_requester_principal
    ON sage.queue_requester (queue_id, principal_id) WHERE principal_id <> '';
`
