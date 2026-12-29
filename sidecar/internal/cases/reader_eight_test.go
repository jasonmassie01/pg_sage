package cases_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/logwatch"
	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/testdb"
)

type readerEightSink struct {
	finding migration.MigrationSafetyFinding
}

func (s *readerEightSink) UpsertMigrationSafetyFinding(
	_ context.Context, f migration.MigrationSafetyFinding,
) (int64, error) {
	s.finding = f
	return 1, nil
}

// The sink is synchronous. Keep both cases serial to verify the saved script
// against the same catalog the detector used for its risk measurements.
func TestReaderEightCaseExport(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "reader_eight_case"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE SCHEMA app;
        CREATE TABLE app.orders(region int);
        INSERT INTO app.orders SELECT generate_series(1,20000);
        ANALYZE app.orders`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.MigrationConfig{Enabled: true, LogDetection: true}
	logFn := func(string, string, ...any) {}
	adv := migration.NewAdvisor(pool, cfg, 190000, "reader", logFn, nil)
	const index = "CREATE INDEX orders_region ON app.orders(region)"
	const batch = index + ";\nCOMMENT ON INDEX app.orders_region IS 'Region lookup'"
	a := readerEightProject(t, adv, batch, true)
	if a.ProposedSQL != "" || a.BlockedReason == "" || a.ScriptOutput.RollbackSQL != "" {
		t.Errorf("expected a review plan: %+v", a)
	}
	tag, err := pool.Exec(ctx, a.ScriptOutput.MigrationSQL)
	if err != nil || tag.String() != "" {
		t.Errorf("expected comments only, got %v %v", tag, err)
	}
	var untouched bool
	err = pool.QueryRow(ctx, "SELECT to_regclass('app.orders_region') IS NULL").Scan(&untouched)
	if err != nil || !untouched {
		t.Errorf("saved batch plan changed the catalog: %v", err)
	}
	a = readerEightProject(t, adv, index+"; -- comment;", false)
	const want = "CREATE INDEX CONCURRENTLY orders_region ON app.orders(region)"
	if a.ProposedSQL != want || a.ScriptOutput.MigrationSQL != want {
		t.Errorf("valid single statement lost its recommendation: %+v", a)
	}
}

func readerEightProject(t *testing.T, adv *migration.Advisor, sql string,
	batch bool) cases.ActionCandidate {
	t.Helper()
	sink := &readerEightSink{}
	detector := migration.NewLogDetector(adv, nil).WithFindingSink(sink)
	inc := detector.ProcessLogEntry(logwatch.LogEntry{PID: 15, Query: sql})
	f := sink.finding
	if inc == nil || f.RuleID != "ddl_index_not_concurrent" || f.ImpactScore <= 0.3 {
		t.Fatalf("missing detected risk: %+v", f)
	}
	if batch && (f.RecommendedSQL != "" ||
		strings.HasPrefix(inc.RecommendedSQL, "CREATE INDEX")) {
		t.Errorf("executable incident or finding for batch: %+v", f)
	}
	c := cases.ProjectFinding(cases.SourceFinding{
		ID: "reader", DatabaseName: f.DatabaseName, Category: migration.SafetyFindingCategory,
		Severity: cases.Severity(f.Severity), ObjectType: f.ObjectType,
		ObjectIdentifier: f.ObjectIdentifier, RuleID: f.RuleID, Title: f.Title,
		RecommendedSQL: f.RecommendedSQL, Detail: f.Detail,
	}, executor.ClassifySQL)
	if len(c.ActionCandidates) != 1 || c.ActionCandidates[0].ScriptOutput == nil {
		t.Fatalf("missing case script: %+v", c.ActionCandidates)
	}
	return c.ActionCandidates[0]
}
