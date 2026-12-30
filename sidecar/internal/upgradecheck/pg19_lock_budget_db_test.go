package upgradecheck

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const testLockName = "max_locks_per_transaction"

// Project only the server inputs. PostgreSQL still runs U6's actual filters,
// grouping and limits. The offline copy rehearsal covers real startup files.
type lockProjection struct {
	pgx.Tx
	source, value string
	files         []string
	malformed     bool
}

func (q lockProjection) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = sp
	return q, nil
}

func (q lockProjection) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == fileSettings19SQL {
		const files = `(SELECT n AS name, 'private-value'::text AS setting,
			CASE WHEN $3::bool THEN 'private-error' END AS error
			FROM pg_catalog.unnest($2::text[]) AS names(n)) AS projected`
		sql = strings.Replace(sql, "pg_catalog.pg_file_settings", files, 1)
		args = append(args, q.files, q.malformed)
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

func (q lockProjection) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == effectiveSettingsSQL {
		const server = `(SELECT $3::text AS name, $4::text AS setting, $5::text AS source)`
		sql = strings.Replace(sql, "pg_catalog.pg_settings", server, 1)
		args = append(args, testLockName, q.value, q.source)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func lockSnapshot(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := catalogread.BeginSnapshot(t.Context(), testdb.Pool(t), Tag, DefaultStatementTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("end lock settings snapshot: %v", err)
		}
	})
	return tx
}

func lockCheck(t *testing.T, tx pgx.Tx, major int, target Target) Check {
	t.Helper()
	in := input{src: source{major: major}, target: target.Normalized()}
	c, err := runOne(t.Context(), tx, checks()[5], in)
	if err != nil || c.ID != "U6" {
		t.Fatalf("U6 for PG%d to %+v: %+v err=%v", major, target, c, err)
	}
	return c
}

func TestPG19LockBudgetOverrides(t *testing.T) {
	t.Parallel()
	tx := lockSnapshot(t)
	for _, tc := range []struct {
		source, value string
		files         []string
		want, shown   string
	}{
		{"default", "64", []string{testLockName}, "configuration file", ""},
		{"configuration file", "64", []string{testLockName, testLockName},
			"configuration file", ""},
		{"configuration file", "256", nil, "configuration file", ""},
		{"command line", "64", nil, "command line", "64"},
		{"command line", "128", nil, "command line", "128"},
		{"command line", "512", nil, "command line", "512"},
	} {
		t.Run(tc.source+tc.value, func(t *testing.T) {
			q := lockProjection{Tx: tx, source: tc.source, value: tc.value, files: tc.files}
			c := lockCheck(t, q, 18, Target{Major: 19})
			missing := tc.source == "configuration file" && len(tc.files) == 0
			if c.Status != Warn || c.Incomplete != missing || c.Total != 1 || len(c.Rows) != 1 {
				t.Fatalf("one explicit override warrants a review: %+v", c)
			}
			r := c.Rows[0]
			if r["name"] != testLockName || r["source"] != tc.want || r["object"] != "server" ||
				r["setting"] != tc.shown || !strings.Contains(r["change"], "capacity") {
				t.Errorf("wrong source, file redaction or capacity explanation: %+v", r)
			}
			if missing && (!strings.Contains(c.Reason, "next start") ||
				strings.Contains(c.Reason, tc.value)) {
				t.Errorf("expected redacted next-start verification: %+v", c)
			}
			checkLockAdvice(t, c)
		})
	}
}

func checkLockAdvice(t *testing.T, c Check) {
	t.Helper()
	text := strings.ToLower(c.Title + " " + c.Reason + " " + c.Rows[0]["change"])
	for _, bad := range []string{"remove", "rename", "prevent startup", "alter system",
		"incompatible", "set max_locks", "private-", "max_locks_per_transaction ="} {
		if strings.Contains(text, bad) {
			t.Errorf("misleading lock advice %q in %s", bad, text)
		}
	}
	loss := strings.Contains(text, "half") || strings.Contains(text, "halve")
	if !strings.Contains(c.Reason, testLockName) || !strings.Contains(c.Reason, "capacity") ||
		!loss || !strings.Contains(text, "rehears") {
		t.Errorf("explain the possible loss of capacity and what to rehearse: %s", text)
	}
	b, stored, _ := reviewBrief(t, c, "self-managed")
	if stored.Status != Warn || len(stored.Rows) != 1 || !maps.Equal(stored.Rows[0], c.Rows[0]) ||
		len(b.Blockers.Items) != 0 || len(b.Checklist) == 0 ||
		stored.Reason != c.Reason || stored.Incomplete != c.Incomplete {
		t.Errorf("lost advisory evidence in the brief: %+v", stored)
	}
	requireLockRehearsal(t, b)
	f := Findings(truthReport(c, PGUpgrade))
	if len(f) != 1 || f[0].Severity != "info" || f[0].Recommendation != c.Reason ||
		f[0].RecommendedSQL != "" || f[0].RollbackSQL != "" {
		t.Errorf("expected one informational finding without SQL: %+v", f)
	}
}

func TestPG19LockBudgetScope(t *testing.T) {
	t.Parallel()
	q := lockProjection{Tx: lockSnapshot(t), source: "command line", value: "64",
		files: []string{testLockName}}
	for _, major := range []int{14, 15, 16, 17, 18} {
		c := lockCheck(t, q, major, Target{Major: 19, Method: PGUpgrade})
		if c.Status != Warn || c.Total != 2 || len(c.Rows) != 2 ||
			c.Rows[0]["source"] != "configuration file" || c.Rows[1]["source"] != "command line" {
			t.Errorf("PG%d must retain both explicit sources: %+v", major, c)
		}
	}
	for _, target := range []Target{{Major: 18}, {Major: 19, Method: Logical},
		{Major: 19, Method: BlueGreen}} {
		if c := lockCheck(t, q, 17, target); c.Status != Pass || c.Total != 0 || len(c.Rows) != 0 {
			t.Errorf("unrelated upgrade %+v picked up the warning: %+v", target, c)
		}
	}
	q.source, q.files = "default", nil
	if c := lockCheck(t, q, 18, Target{Major: 19}); c.Status != Pass || c.Total != 0 ||
		c.Incomplete || len(c.Rows) != 0 {
		t.Errorf("return to the untouched old default must clear the warning: %+v", c)
	}
}

func TestPG19LockBudgetReadGaps(t *testing.T) {
	t.Parallel()
	q := lockProjection{Tx: lockSnapshot(t), source: "command line", value: "64",
		files: []string{testLockName}}
	for missing, kept := range map[string]string{
		fileSettings19SQL: "command line", effectiveSettingsSQL: "configuration file",
	} {
		c := lockCheck(t, missingCatalog{q, missing}, 18, Target{Major: 19})
		if c.Status != Warn || !c.Incomplete || c.SQLState != "42P01" || c.Total != 1 ||
			len(c.Rows) != 1 || c.Rows[0]["source"] != kept ||
			!strings.Contains(c.Reason, "check") || strings.Contains(c.Reason, "fixture_missing") {
			t.Errorf("an independent failed read hid %s: %+v", kept, c)
		}
	}
	q.source, q.malformed = "default", true
	c := lockCheck(t, q, 18, Target{Major: 19})
	if c.Status != Warn || !c.Incomplete || c.Total != 1 || strings.Contains(c.Reason, "private-") {
		t.Errorf("keep positive evidence alongside a file parse error: %+v", c)
	}
	q.files = nil
	c = lockCheck(t, missingCatalog{q, fileSettings19SQL}, 18, Target{Major: 19})
	if c.Status != Unknown || !c.Incomplete || c.Total != 0 || c.SQLState != "42P01" {
		t.Errorf("no positive evidence and an unreadable file cannot clear U6: %+v", c)
	}
}

func TestPG19LockBudgetMixed(t *testing.T) {
	t.Parallel()
	q := lockProjection{Tx: lockSnapshot(t), source: "default", value: "64",
		files: []string{testLockName, "io_workers"}}
	c := lockCheck(t, q, 18, Target{Major: 19})
	if c.Status != Warn || c.Total != 2 || !strings.Contains(c.Reason, "prevent startup") ||
		!strings.Contains(c.Reason, "Remove or replace io_workers at") ||
		!strings.Contains(c.Reason, testLockName) {
		t.Errorf("only the removed setting threatens startup: %+v", c)
	}
	stored := make([]Row, MaxRows)
	for i := range stored {
		stored[i] = Row{"source": "routine", "name": "escape_string_warning"}
	}
	files := []Row{{"source": "configuration file", "name": testLockName}}
	out := Check{Total: MaxRows + 1}
	settingVerdict(&out, Target{Major: 19, Method: PGUpgrade}, nil, stored, files)
	if out.Status != Block || len(out.Rows) != MaxRows ||
		!strings.Contains(out.Reason, "restore") || !strings.Contains(out.Reason, "capacity") ||
		strings.Contains(out.Reason, "prevent startup") ||
		!slices.ContainsFunc(out.Rows, func(r Row) bool { return r["name"] == testLockName }) {
		t.Errorf("keep the blocker and sampled lock warning separate: %+v", out)
	}
}
