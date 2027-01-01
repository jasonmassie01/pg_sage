package migration

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/logwatch"
)

func TestReviewPlanRepackLog(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]bool{
		"repack app.orders":                            true,
		"/* job */ REPACK(CONCURRENTLY) app.orders":    true,
		"SET lock_timeout='200ms';\nREPACK app.orders": true,
		"REPACK": true, "REPACKED": false,
		"SELECT 'REPACK app.orders'": false, "-- REPACK": false, "": false,
	} {
		entry := logwatch.LogEntry{Query: query}
		if got := extractDDLFromEntry(entry); (got != "") != want {
			t.Errorf("query %q matched %q, want match %t", query, got, want)
		}
		entry = logwatch.LogEntry{Message: "statement: " + query}
		if got := extractDDLFromEntry(entry); (got != "") != want {
			t.Errorf("message %q matched %q, want match %t", query, got, want)
		}
	}
}

// On 14–18, exercise the same activity filter with a supported rewrite.
func TestReviewPlanBlockedLiveDDL(t *testing.T) {
	pool, ctx := requireDB(t)
	var version int
	if err := pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").
		Scan(&version); err != nil {
		t.Fatal(err)
	}
	schema := createSchema(t, pool, ctx)
	table := schema + ".orders"
	if _, err := pool.Exec(ctx, "CREATE TABLE "+table+" (id int primary key)"); err != nil {
		t.Fatal(err)
	}
	ddl := "ALTER TABLE " + table + " ADD COLUMN c int DEFAULT random()"
	want := "ddl_add_column_volatile_default"
	if version >= 190000 {
		ddl = "REPACK " + table
		want = "ddl_repack"
	}
	b := startBlockedDDL(t, fixtureDSN(t), table, ddl)
	a := newTestAdvisor(t, pool)
	a.pgVersion = version
	d := newTestDetector(t, pool, a)
	found, err := d.PollOnce(ctx)
	if err != nil || d.knownQueries[b.pid] != ddl {
		t.Fatalf("activity missed %q, error %v", ddl, err)
	}
	if version >= 190000 && !parserAvailable {
		// The portable reader sees the query, but cannot classify 19-only syntax.
		return
	}
	for _, inc := range found {
		if len(inc.SignalIDs) > 0 && inc.SignalIDs[0] == want {
			return
		}
	}
	t.Fatalf("no %s incident for blocked %q: %+v", want, ddl, found)
}
