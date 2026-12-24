package modelgate

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The concurrent gate test covers racing ticks. This one checks that an
// unprepared connection persists adverse evidence without granting authority.
func TestGateDB_UnpreparedEvidence(t *testing.T) {
	base, ctx := livePool(t)
	cfg := base.Config()
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	gate := newGate(pool)
	for range 2 {
		result := evaluate(t, ctx, gate, "unrated", tick0)
		if result.M1.Eligible || authority(t, ctx, pool, "unrated") {
			t.Fatal("missing evidence made model eligible or granted authority")
		}
	}
	rows, err := queryRows(ctx, pool, "unprepared evaluations",
		"SELECT "+rowColumns+" FROM sage.review_gate WHERE tick=$1 ORDER BY rule", tick0)
	if err != nil || len(rows) != 2 || rows[0].Rule != "G-M1" || rows[1].Rule != "G-M2" {
		t.Fatalf("expected one row per rule, got %d, err=%v", len(rows), err)
	}
	for _, row := range rows {
		if row.Model != "unrated" || row.Evidence.Reviews.K != 0 || row.ApprovedBy != "" ||
			row.Verdict == StateGranted || row.Reason == "" {
			t.Fatalf("invalid evidence or grant: %+v", row)
		}
	}
}
