package schema

const ddlCheckupDay = `
CREATE TABLE IF NOT EXISTS sage.checkup_day(
 database_name text NOT NULL,
 day date NOT NULL,
 checked_at timestamptz NOT NULL,
 to_fix int NOT NULL,
 cant_tell int NOT NULL,
 ok int NOT NULL,
 open_ids text[] NOT NULL,
 evidence jsonb NOT NULL,
 PRIMARY KEY (database_name, day)
);`
