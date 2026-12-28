package cases

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The caller left ProposedSQL empty deliberately. Observed text and rollout
// notes must remain inert even after saving the result as a regular SQL file.
func TestReviewPlanCannotRunEvidence(t *testing.T) {
	for label, nl := range map[string]string{"lf": "\n", "crlf": "\r\n", "cr": "\r"} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			sql := reviewPlanSample(t, nl)
			for _, line := range strings.FieldsFunc(sql, func(c rune) bool {
				return c == '\r' || c == '\n'
			}) {
				if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "-- ") {
					t.Errorf("line is executable: %q", line)
				}
			}
			if !strings.Contains(sql, "Rehearse on a copy") {
				t.Errorf("lost guidance: %q", sql)
			}
		})
	}
}

func reviewPlanSample(t *testing.T, nl string) string {
	t.Helper()
	f := SourceFinding{ID: "800", DatabaseName: "review", Category: "migration_safety",
		Severity: SeverityCritical, ObjectType: "migration",
		ObjectIdentifier: "public.orders:ddl_alter_table_lock:01", Title: "Review change",
		Detail: map[string]any{
			"original_sql": "SET lock_timeout = '500ms';" + nl +
				"ALTER TABLE public.orders ADD COLUMN region int;",
			"safe_alternative": "Rehearse on a copy." + nl + "ANALYZE public.orders;",
		}}
	got := projectFinding(f)
	if len(got.ActionCandidates) != 1 {
		t.Fatalf("expected one review action: %+v", got.ActionCandidates)
	}
	a := got.ActionCandidates[0]
	if a.ActionType != "ddl_preflight" || a.BlockedReason == "" || a.ProposedSQL != "" ||
		a.ScriptOutput == nil || a.ScriptOutput.RollbackSQL != "" {
		t.Fatalf("expected only a blocked plan: %+v", a)
	}
	return a.ScriptOutput.MigrationSQL
}

func TestReviewPlanSavedScriptMakesNoChange(t *testing.T) {
	ctx := context.Background()
	c, err := pgx.Connect(ctx, testdb.CreateDatabase(t, "review_plan"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	if _, err = c.Exec(ctx, "CREATE TABLE public.orders(id int)"); err != nil {
		t.Fatal(err)
	}
	script := reviewPlanSample(t, "\n")
	result, err := c.Exec(ctx, script)
	if err != nil || result.String() != "" {
		t.Errorf("expected a comment-only file, got %q, %v", result, err)
	}
	var names []string
	err = c.QueryRow(ctx, `SELECT array_agg(attname::text ORDER BY attnum)
		FROM pg_attribute WHERE attrelid='public.orders'::regclass AND attnum>0
		AND NOT attisdropped`).Scan(&names)
	if err != nil || len(names) != 1 || names[0] != "id" {
		t.Fatalf("observed SQL ran when saving a plan: %v, %v", names, err)
	}
}
