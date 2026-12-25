package schema

const ddlBackupAnswer = `
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS sage.backup_answer (
    database_name text PRIMARY KEY CHECK (length(database_name) BETWEEN 1 AND 200),
    identity text NOT NULL,
    version bigint NOT NULL DEFAULT 0,
    who text NOT NULL DEFAULT '' CHECK (who IN ('','host','own','nobody','unsure')),
    tested_on date,
    remind_months int NOT NULL DEFAULT 3 CHECK (remind_months IN (3,6)),
    note text NOT NULL DEFAULT '' CHECK (length(note) <= 500),
    answered_by text, answered_at timestamptz,
    disk_host_at timestamptz,
    disk_bytes bigint CHECK (disk_bytes BETWEEN 1 AND 1125899906842624),
    CHECK (tested_on IS NULL OR who IN ('host','own'))
);
`
