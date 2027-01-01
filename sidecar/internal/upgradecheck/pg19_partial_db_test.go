package upgradecheck

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Fail a single chosen catalog read with a real database error. All other
// reads and transaction semantics are real, including the need to recover
// the snapshot after that SQLSTATE. Avoid modifying shared catalog ACLs.
type missingCatalog struct {
	pgx.Tx
	relation string
}

func (q missingCatalog) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return missingCatalog{sp, q.relation}, nil
}

const missingSQL = "SELECT 1 FROM pg_catalog.fixture_missing_upgrade_relation"

func (q missingCatalog) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, q.relation) {
		return q.Tx.Query(ctx, missingSQL)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func (q missingCatalog) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, q.relation) {
		return q.Tx.QueryRow(ctx, missingSQL)
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

func proofInput(t *testing.T, d liveDB) (pgx.Tx, input) {
	t.Helper()
	tx, in := currentCatalog(t, d)
	// A PG19 server exercises the catalog path only. The PG14 and PG18
	// runs supply the actual old cluster inputs.
	in.src.major = min(d.major, 18)
	in.target = Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}
	return tx, in
}

func expectPartial(t *testing.T, d liveDB, tx pgx.Tx, in input, c check, missing string,
	want Status) Check {
	t.Helper()
	got, err := runOne(d.ctx, missingCatalog{tx, missing}, c, in)
	if err != nil || got.Status != want || got.SQLState != "42P01" ||
		strings.Contains(got.Reason, "fixture_missing_upgrade_relation") {
		t.Fatalf("%s missing %s: got %+v err=%v, expected %s plus SQLSTATE", c.id, missing,
			got, err, want)
	}
	var value int
	if err := tx.QueryRow(d.ctx, "SELECT 23").Scan(&value); err != nil || value != 23 {
		t.Fatalf("lost transaction after partial evidence: value=%d err=%v", value, err)
	}
	return got
}

func TestPG19ProofSlotSurvivesSubscriberFailure(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	slot := "proof_" + randomSuffix(t)
	createUpgradeSlot(t, d, slot)
	tx, in := proofInput(t, d)
	want := Unknown
	if d.major < 17 {
		want = Block
	}
	got := expectPartial(t, d, tx, in, check{"U3", "Replication", checkReplication},
		"pg_catalog.pg_subscription", want)
	if got.Total != 1 || len(got.Rows) != 1 || got.Rows[0]["slot"] != slot ||
		!strings.Contains(strings.ToLower(got.Reason), "subscription") {
		t.Fatalf("lost slot or inaccessible subscriptions: %+v", got)
	}
	rep := Report{SourceMajor: in.src.major, Target: in.target, Checks: []Check{got}}
	plan := slotSection(rep, BriefOptions{})
	if plan.State != SectionUnknown || plan.SQLState != "42P01" || plan.Total != 1 ||
		len(plan.Items) != 1 || plan.Items[0].Name != slot || len(Findings(rep)) != 1 {
		t.Fatalf("brief lost partial slot evidence: %+v", plan)
	}
	if want == Block && len(blockerSection(rep, ExtensionSection{}).Items) != 1 {
		t.Fatal("pre-17 slot lost its confirmed blocker")
	}
}

func TestPG19ProofSettingsSurvivePartialRead(t *testing.T) {
	testdb.SkipUnlessLive(t)
	d := newDBOn(t, testdb.Exclusive(t, "check file and stored settings independently"), "")
	if d.major < 19 {
		stagePendingStrings(t, d)
		db := pgx.Identifier{d.name}.Sanitize()
		d.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on",
			`CREATE FUNCTION public.bad_setting() RETURNS int LANGUAGE sql
              SET escape_string_warning=on AS 'SELECT 1'`)
	}
	for _, tc := range []struct{ missing, kept string }{
		{"pg_catalog.pg_db_role_setting", "bad_setting"},
		{"pg_catalog.pg_proc", d.name},
		{"pg_catalog.pg_settings", "bad_setting"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			tx, in := proofInput(t, d)
			want := Block
			if d.major >= 19 {
				want = Unknown
			}
			got := expectPartial(t, d, tx, in, check{"U6", "Settings", checkSettings}, tc.missing, want)
			text := fmt.Sprint(got.Rows)
			if !strings.Contains(strings.ToLower(got.Reason), "check") ||
				(d.major < 19 && (!strings.Contains(text, tc.kept) ||
					!strings.Contains(text, "configuration file") ||
					!strings.Contains(got.Reason, "startup"))) {
				t.Fatalf("partial settings evidence missing: %+v", got)
			}
			_, stored, _ := reviewBrief(t, got, "self-managed")
			if stored.SQLState != "42P01" || stored.Status != want || stored.Total != got.Total {
				t.Fatalf("brief lost the partial result: %+v", stored)
			}
		})
	}
}

func TestPG19ProofMaskedLaunchOptions(t *testing.T) {
	d := newDB(t, "")
	db := pgx.Identifier{d.name}.Sanitize()
	d.exec(t, "ALTER DATABASE "+db+" SET standard_conforming_strings=on")
	d.pool.Reset()
	tx, in := proofInput(t, d)
	c := check{"U6", "Settings", checkSettings}
	got, err := runOne(d.ctx, tx, c, in)
	if err != nil || got.Status != Unknown || got.Total != 0 || len(got.Rows) != 0 ||
		!strings.Contains(strings.ToLower(got.Reason), "startup options") {
		t.Fatalf("a valid override cannot prove the server startup options: %+v err=%v", got, err)
	}
	b, stored, _ := reviewBrief(t, got, "self-managed")
	if stored.Status != Unknown || len(b.Blockers.Items) != 0 ||
		len(b.Blockers.Unknown) != 1 || b.Blockers.Unknown[0] != "U6" ||
		!strings.Contains(strings.ToLower(stored.Reason), "startup options") {
		t.Fatalf("startup gap was lost or treated as a blocker: %+v", b.Blockers)
	}
}
