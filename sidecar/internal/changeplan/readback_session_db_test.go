package changeplan

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func databaseSettingStep(database, value string) Step {
	return Step{Ordinal: 1, Kind: KindAction, ActionType: "alter_database_guc",
		Setting:     "work_mem",
		ProposedSQL: "ALTER DATABASE " + database + " SET work_mem = '" + value + "'",
		RollbackSQL: "ALTER DATABASE " + database + " RESET work_mem",
		Metric:      MetricReadback, ExpectedDirection: DirectionNone, ExpectedSource: SourceNone}
}

// ALTER DATABASE SET reaches new sessions only. The judge must not read the
// setting back on a pooled session that predates the change.
func TestJudgeReadbackAlterDatabaseOnRetainedSession(t *testing.T) {
	base := planPool(t, "readback_retained")
	ctx := context.Background()
	cfg := base.Config()
	cfg.MinConns, cfg.MaxConns = 1, 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var database, before string
	err = pool.QueryRow(ctx, `SELECT current_database(), current_setting('work_mem')`).
		Scan(&database, &before)
	if err != nil || before == "64MB" {
		t.Fatalf("warm the session: %q %v", before, err)
	}
	quoted := pgx.Identifier{database}.Sanitize()
	if _, err := pool.Exec(ctx, "ALTER DATABASE "+quoted+" SET work_mem = '64MB'"); err != nil {
		t.Fatal(err)
	}
	var retained string
	err = pool.QueryRow(ctx, `SELECT current_setting('work_mem')`).Scan(&retained)
	if err != nil || retained != before {
		t.Fatalf("the test needs the retained session to predate the change: %q %v", retained, err)
	}
	d := NewDBVerdicts(pool)
	now := time.Now()
	for _, tc := range []struct{ name, database, value, want string }{
		{"landed", quoted, "64MB", "improved"},
		{"unquoted name", database, "64MB", "improved"},
		{"another value", quoted, "128MB", "insufficient_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := d.judgeReadback(ctx, databaseSettingStep(tc.database, tc.value), now)
			if err != nil || got.Verdict != tc.want {
				t.Fatalf("verdict %q (want %q): %+v %v", got.Verdict, tc.want, got.Detail, err)
			}
		})
	}
	_, err = d.judgeReadback(ctx, databaseSettingStep(`"no_such_database"`, "64MB"), now)
	if err == nil {
		t.Fatal("a database that cannot be reached was judged")
	}
}
