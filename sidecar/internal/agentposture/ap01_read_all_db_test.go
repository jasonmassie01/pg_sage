package agentposture

import (
	"fmt"
	"testing"
)

func TestAP01BroadReadInherited(t *testing.T) {
	f := exclusiveFixture(t, "count only the tables exposed by this grant")
	// A fresh test database can already contain an extension's tables,
	// e.g. hint_plan.hints. The predefined grant also exposes these.
	var baseline int
	err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM pg_catalog.pg_tables
 WHERE schemaname NOT IN ('pg_catalog','information_schema','sage')
 AND schemaname !~ '^pg_(temp|toast)' `).Scan(&baseline)
	if err != nil {
		t.Fatal(err)
	}
	role := f.role("reader_bot_", "NOLOGIN")
	group := f.role("readers_", "NOLOGIN")
	f.exec("CREATE TABLE "+f.q("customers")+"(id int, email text, password_hash text)",
		"GRANT "+group+" TO "+role)
	env := f.env(func(e *Env) {
		f.agent(e, role, SourceClientHint)
	})
	requireNoFinding(t, f.run("AP-01", env), role)
	f.exec("GRANT pg_read_all_data TO " + group)
	o := f.run("AP-01", env)
	hit := requireFinding(t, o, role, Warning)
	var readable int
	err = f.pool.QueryRow(f.ctx, `SELECT count(*) FROM pg_catalog.pg_tables
 WHERE schemaname NOT IN ('pg_catalog','information_schema','sage')
 AND schemaname !~ '^pg_(temp|toast)'
 AND has_schema_privilege($1::name, schemaname, 'USAGE')
 AND has_table_privilege($1::name, format('%I.%I',schemaname,tablename), 'SELECT')`,
		role).Scan(&readable)
	if err != nil || readable != baseline+1 {
		t.Fatalf("grant exposes %d tables, want %d: %v", readable, baseline+1, err)
	}
	count := fmt.Sprintf("covers %d table(s) and 2 likely private columns", readable)
	requireContains(t, "exposure", hit.Detail, "pg_read_all_data", count, "row")
	requireContains(t, "indirect", hit.Caveat, "inherited")
	f.exec("REVOKE pg_read_all_data FROM " + group)
	requireNoFinding(t, f.run("AP-01", env), role)
}
