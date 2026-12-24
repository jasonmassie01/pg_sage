package runtime

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/migration/plan"
	"github.com/pg-sage/sidecar/internal/migration/rehearsal"
	"github.com/pg-sage/sidecar/internal/tuning"
)

// A transaction-local statement relation makes ties and foreign database IDs
// deterministic without resetting statistics shared with other test packages.
func TestMigrationWorkloadScopesAndRanksBeforeTakingTwenty(t *testing.T) {
	pool := migrationRuntimePool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const fixture = `CREATE TEMP TABLE workload_sample ON COMMIT DROP AS
 SELECT CASE WHEN i = 24 THEN 0::oid ELSE oid END AS dbid,
        CASE WHEN i <> 23 THEN i::bigint END AS queryid,
        CASE WHEN i = 22 THEN 'SELECT * FROM public.migration_run'
             WHEN i <> 21 THEN 'SELECT * FROM sage.migration_run' END AS query,
        (i / 2) AS total_exec_time
 FROM pg_database CROSS JOIN generate_series(0,24) i
 WHERE datname = current_database()`
	if _, err := tx.Exec(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	table := plan.TableFacts{Schema: "sage", Name: "migration_run"}
	known, err := knownSchemas(ctx, tx, table.Name)
	if err != nil || len(known[table.Name]) == 0 {
		t.Fatalf("catalog lookup: %v %v", known, err)
	}
	got, err := referencingStatements(ctx, tx, "pg_temp.workload_sample", known, table)
	if err != nil || len(got) != 20 {
		t.Fatalf("ranked workload: %+v, %v", got, err)
	}
	// IDs 0 and 1 tie for last. ID 1 falls just outside the top twenty.
	want := []int64{20, 18, 19, 16, 17, 14, 15, 12, 13, 10, 11, 8, 9, 6, 7, 4, 5, 2, 3, 0}
	for i, id := range want {
		if got[i].QueryID != id || got[i].Text != "SELECT * FROM sage.migration_run" {
			t.Fatalf("statement %d = %+v, want ID %d in sage", i, got[i], id)
		}
	}
}

// The before and after scans are deliberately sequential. A rejected
// baseline must never acquire a successful after measurement.
func TestMigrationWorkloadKeepsRejectedBaselineSeparate(t *testing.T) {
	pool := migrationRuntimePool(t)
	ctx := t.Context()
	runner := NewPostgresRehearsalRunner(0, 0)
	samples := []AffectedStatement{
		{QueryID: 37, Text: "SELECT 1; SELECT 2"},
		{QueryID: 38, Text: "SELECT 1"},
	}
	before, err := runner.measureSide(ctx, pool, samples, nil)
	if err != nil || len(before) != 2 || !errors.Is(before[0].err, tuning.ErrNotOneStatement) ||
		before[1].err != nil {
		t.Fatalf("baseline = %+v, %v", before, err)
	}
	after, err := runner.measureSide(ctx, pool, samples, before)
	if err != nil || len(after) != 2 || !after[0].skipped || after[1].skipped {
		t.Fatalf("after = %+v, %v", after, err)
	}
	got := pairAll(samples, before, after)
	if len(got) != 2 || got[0].QueryID != 37 || got[0].Unmeasured != rehearsal.UnmeasuredNotOne ||
		got[0].AfterPlanHash != "" || got[1].QueryID != 38 || got[1].Unmeasured != "" ||
		got[1].BeforePlanHash == "" || got[1].BeforePlanHash != got[1].AfterPlanHash {
		t.Fatalf("paired measurements = %+v", got)
	}
}

func TestMigrationInvalidEvidenceCannotOverwriteARecordedFailure(t *testing.T) {
	pool := migrationRuntimePool(t)
	ctx := t.Context()
	recorder := NewPostgresRecorder(pool)
	zero := int64(0)
	record := Record{Request: request(), EvidenceID: "ev_runtime_invalid_cost",
		Verdict: VerdictFailed, CloneReceipt: 93, Measurement: &rehearsal.Measurement{
			AffectedQueries: []rehearsal.QueryMeasurement{
				{QueryID: 17, BeforeBlocks: &zero, Unmeasured: "column disappeared"},
			},
		}}
	if err := recorder.Record(ctx, record); err != nil {
		t.Fatal(err)
	}
	record.Verdict = VerdictExpanded
	record.Measurement.AffectedQueries[0].AfterCost = math.Inf(1)
	if err := recorder.Record(ctx, record); err == nil ||
		!strings.Contains(err.Error(), "encode migration measurement") {
		t.Fatalf("invalid measurement error = %v", err)
	}
	var verdict, receipt, reason string
	var before, after *int64
	err := pool.QueryRow(ctx, `SELECT verdict,clone_id,
  measurement#>>'{affected_queries,0,unmeasured}',
  (measurement#>>'{affected_queries,0,before_blocks}')::bigint,
  (measurement#>>'{affected_queries,0,after_blocks}')::bigint
  FROM sage.migration_run WHERE evidence_id=$1`, record.EvidenceID).
		Scan(&verdict, &receipt, &reason, &before, &after)
	if err != nil || verdict != "failed" || receipt != "93" || reason != "column disappeared" ||
		before == nil || *before != 0 || after != nil {
		t.Fatalf("stored verdict=%q receipt=%q reason=%q blocks=%v,%v err=%v",
			verdict, receipt, reason, before, after, err)
	}
}
