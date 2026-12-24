package schema

// Answers are local to the queue. A single row per answer key survives
// queue retention. A fresh decision allocates a new id even on replacement,
// so a stale Ask again cannot silently withdraw a newer answer.
const ddlChangeAnswer = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.change_answer (
    id bigserial PRIMARY KEY,
    database_name text NOT NULL CHECK (length(database_name)>0),
    queue_id bigint NOT NULL,
    kind text NOT NULL,
    object text NOT NULL,
    answer text NOT NULL CHECK (answer IN ('not_now','never')),
    sql_sha256 text NOT NULL,
    until timestamptz,
    urgency text NOT NULL CHECK (urgency IN ('now','plan','tidy')),
    note text NOT NULL DEFAULT '' CHECK (length(note)<=500),
    answered_by bigint NOT NULL,
    answered_at timestamptz NOT NULL DEFAULT now(),
    withdrawn_at timestamptz,
    withdrawn_by bigint,
    approved_at timestamptz,
    CHECK ((answer='not_now')=(until IS NOT NULL)),
    CHECK ((answer='not_now')=(length(sql_sha256)=64)),
    CHECK (answer<>'never' OR urgency<>'now'),
    UNIQUE (database_name,kind,object,answer,sql_sha256)
);
CREATE INDEX IF NOT EXISTS change_answer_queue ON sage.change_answer(queue_id);
`
