package evidence_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

func TestMain(m *testing.M) {
	os.Exit(testdb.Run(m.Run, "internal/review/bridge/evidence"))
}

// Build is a deterministic read in the supplied transaction. Worker races
// and conflicting table locks are covered by the parent bridge package.
func TestReceiptScopeAndTarget(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Pool(t)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seed.Regression(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id int64
	var physical string
	err = tx.QueryRow(ctx, `WITH grade AS (
 INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
 VALUES('orders','review','v1','done',now()) RETURNING id)
 INSERT INTO sage.review_investigation(run_id,database_name,owner,lease_until,deadline,
 remaining_calls,remaining_tokens,profile,model,prompt,state)
 SELECT id,'orders','owner',now(),now()+interval '1 day',4,5,'profile','model',
 'prompt','investigating' FROM grade RETURNING run_id,current_database()`).Scan(&id, &physical)
	if err != nil {
		t.Fatal(err)
	}
	to := time.Now().UTC().Truncate(time.Hour)
	read := func(scope string) evidence.Pilot {
		p, err := evidence.Build(ctx, tx, scope, id, 1, "-9223372036854775807", 100, 2.5,
			to.Add(-2*time.Hour), to)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := read("orders")
	checkReceipt(t, p, physical, read)
	checkHistoricalWatch(t, tx, read("orders"))
	checkQueryBinding(t, tx, p, read)
	checkRegressionType(t, tx, read)
	for _, sql := range []string{"CREATE INDEX equivalent ON pilot_ops(region)",
		"UPDATE sage.findings SET rollback_sql='other'",
		"UPDATE sage.findings SET recommended_sql=NULL"} {
		if _, err = tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		if got := read("orders"); got.Proposal != nil || got.Revision == p.Revision {
			t.Fatalf("stale target still proposed: %+v", got)
		}
	}
}

func checkReceipt(t *testing.T, p evidence.Pilot, physical string,
	read func(string) evidence.Pilot) {
	t.Helper()
	if p.DatabaseOID == 0 || p.PhysicalDatabase != physical || p.Database != "orders" ||
		p.Proposal == nil ||
		p.Proposal.SQL != seed.DDL || p.Proposal.RollbackSQL != seed.DropDDL ||
		p.Proposal.TableOID == 0 ||
		len(p.Proposal.KeyAttributes) != 1 || p.Proposal.KeyAttributes[0].Name != "region" ||
		p.Revision != read("orders").Revision || len(p.Revision) != 64 ||
		read("elsewhere").Proposal != nil {
		t.Fatalf("unexpected receipt %+v", p)
	}
}

// The optimizer can attach every statement in a table's workload to one
// candidate. Such a list is not a per-query measurement for this pilot.
func checkQueryBinding(t *testing.T, tx pgx.Tx, original evidence.Pilot,
	read func(string) evidence.Pilot) {
	t.Helper()
	const update = `UPDATE sage.findings
 SET detail=jsonb_set(detail,'{queryids}',$1::jsonb) WHERE category='missing_index'`
	const query = "-9223372036854775807"
	cases := []struct{ name, ids string }{
		{"mixed", "[" + query + ",42]"},
		{"wrong singleton", "[-9223372036854775806]"},
		{"duplicated", "[" + query + "," + query + "]"},
		{"empty", "[]"}, {"null", "null"}, {"scalar", query}, {"object", "{}"},
		{"string", `["-9223372036854775807"]`},
		{"nested", "[[" + query + "]]"},
		{"decimal", "[" + query + ".0]"},
		{"invalid element", "[null]"},
		{"beyond int64", "[9223372036854775808]"},
	}
	for _, tc := range cases {
		tag, err := tx.Exec(t.Context(), update, tc.ids)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("update %s: %v %v", tc.name, tag, err)
		}
		got := read("orders")
		if got.Proposal != nil || got.Status != "observe" || !got.AdvisoryOnly ||
			got.Revision == original.Revision || len(got.EvidenceIDs) != 2 {
			t.Errorf("unbound recommendation from %s: %+v", tc.name, got)
		}
	}
	if _, err := tx.Exec(t.Context(), update, "["+query+"]"); err != nil {
		t.Fatal(err)
	}
	valid := read("orders")
	checkWatchTerms(t, valid.Proposal, query)
	if valid.Proposal == nil || valid.Status != "proposed" || valid.Revision != original.Revision ||
		!strings.Contains(valid.Proposal.Verification, "Manually") ||
		!strings.Contains(valid.Proposal.Abort, "manually") {
		t.Fatalf("lost exact query match or misstated the peer check: %+v", valid)
	}
}

func checkRegressionType(t *testing.T, tx pgx.Tx, read func(string) evidence.Pilot) {
	t.Helper()
	const update = `UPDATE sage.findings SET detail=jsonb_set(detail,'{queryid}',$1::jsonb)
 WHERE category='query_regression'`
	for _, raw := range []string{`"-9223372036854775807"`, "null", "{}", "[-9223372036854775807]"} {
		if _, err := tx.Exec(t.Context(), update, raw); err != nil {
			t.Fatal(err)
		}
		got := read("orders")
		if got.Proposal != nil || got.Status != "observe" || len(got.EvidenceIDs) != 1 {
			t.Fatalf("invalid regression ID %s matched an index: %+v", raw, got)
		}
	}
	if _, err := tx.Exec(t.Context(), update, "-9223372036854775807"); err != nil {
		t.Fatal(err)
	}
}

// A warm system may have zero physical reads on both sides. Only mean
// duration is the goal. Total buffer accesses are a guardrail.
func checkWatchTerms(t *testing.T, proposal *evidence.IndexAdvice, query string) {
	t.Helper()
	if proposal == nil ||
		proposal.ExpectedEffect != "Lower mean execution time per call for query "+query+"." {
		t.Fatalf("expected a duration goal, not a physical I/O forecast: %+v", proposal)
	}
	for _, part := range []string{"hits plus reads", "10%", "15 samples", "30 calls", "60 minutes"} {
		if !strings.Contains(proposal.Verification, part) {
			t.Errorf("watch terms omit %s: %s", part, proposal.Verification)
		}
	}
}

// Reconstruct an earlier genuine discovery. Rechecking must regenerate the
// exact prior watch text and digest without accepting altered SQL or arbitrary terms.
func checkHistoricalWatch(t *testing.T, tx pgx.Tx, p evidence.Pilot) {
	t.Helper()
	p.Proposal.Verification = strings.Replace(p.Proposal.Verification,
		"15 samples", "30 samples", 1)
	p.Revision = ""
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	read := func(revision string) evidence.Pilot {
		r, err := evidence.Recheck(t.Context(), tx, p.Database, p.RunID, 1, p.QueryID,
			p.Calls, p.Ratio, p.From, p.To, revision)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got := read(p.Revision); !reflect.DeepEqual(got, p) ||
		!strings.Contains(got.Proposal.Verification, "30 samples and 30 calls") {
		t.Fatalf("historical disclosure changed: %+v", got)
	}
	if got := read("invalid"); got.Revision == p.Revision || got.Revision == "invalid" ||
		!strings.Contains(got.Proposal.Verification, "15 samples and 30 calls") {
		t.Fatalf("unknown revision selected historical terms: %+v", got)
	}
}
