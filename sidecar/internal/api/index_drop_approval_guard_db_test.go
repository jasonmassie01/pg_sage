package api

import (
	"net/http"
	"strings"
	"testing"
)

// CHG-04 accept 2 at the click: the kept copy changed since the card was
// drawn. The yes is refused with its reason, and the question is retired.
func TestIndexDropApproval_KeptCopyChangedBeforeTheClick(t *testing.T) {
	changes := map[string]string{
		"unusable": `UPDATE pg_index SET indisvalid = false
			WHERE indexrelid = 'public.st_a'::regclass`,
		"replaced": `ALTER INDEX public.st_a RENAME TO st_old;
			CREATE INDEX st_a ON public.orders (total)`,
		"condition": `DROP INDEX public.st_a;
			CREATE INDEX st_a ON public.orders (status) WHERE id > 5`,
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
				"CREATE INDEX st_b ON public.orders (status)")
			fx.runRules(t, "duplicate_index", "public.st_b")
			hash := fx.queueCard(t)
			if _, err := fx.pool.Exec(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			code, body := fx.approve(t, hash)
			text, _ := body["error"].(string)
			if code != http.StatusConflict || body["code"] != "content_changed" ||
				!strings.Contains(text, "`st_a` was the copy to keep") {
				t.Fatalf("approve = HTTP %d %v, want 409 content_changed", code, body)
			}
			status, reason := fx.status(t)
			if status != "superseded" || reason != "changed_meanwhile" || fx.executions(t) != 0 {
				t.Fatalf("status = %s with %d runs, want superseded and none", status,
					fx.executions(t))
			}
			if fx.definition(t, "public.st_b") == "" {
				t.Fatal("st_b was dropped")
			}
		})
	}
}

// The other route to the same drop answers with the same code.
func TestIndexDropApproval_ExecuteRouteSaysWhy(t *testing.T) {
	fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
		"CREATE INDEX st_b ON public.orders (status)")
	fx.runRules(t, "duplicate_index", "public.st_b")
	if _, err := fx.pool.Exec(t.Context(), "DROP INDEX public.st_a"); err != nil {
		t.Fatal(err)
	}
	code, body := cardCall(t, fx.router(t, operatorUser()), http.MethodPost,
		"/api/v1/actions/execute", map[string]any{"database": "orders",
			"finding_id": fx.findingID, "sql": fx.sql})
	if code != http.StatusConflict || body["code"] != "content_changed" ||
		body["error"] != "`st_a` was the copy to keep, and it is gone." {
		t.Fatalf("execute = HTTP %d %v", code, body)
	}
}

func TestIndexDropApproval_DirectRetiresOnlyStaleQuestion(t *testing.T) {
	fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
		"CREATE INDEX st_b ON public.orders (status)")
	fx.runRules(t, "duplicate_index", "public.st_b")
	fx.queueCard(t)
	if _, err := fx.pool.Exec(t.Context(), "DROP INDEX public.st_a"); err != nil {
		t.Fatal(err)
	}
	code, body := cardCall(t, fx.router(t, operatorUser()), http.MethodPost,
		"/api/v1/actions/execute", map[string]any{"database": "orders",
			"finding_id": fx.findingID, "sql": fx.sql})
	status, reason := fx.status(t)
	if code != 409 || body["code"] != "content_changed" || status != "superseded" ||
		reason != "changed_meanwhile" || fx.executions(t) != 0 {
		t.Fatalf("execute=%d %v queue=%s (%s)", code, body, status, reason)
	}
	var state string
	err := fx.pool.QueryRow(t.Context(), `SELECT r.state FROM sage.recommendation r
        JOIN sage.action_queue a ON a.recommendation_id=r.id WHERE a.id=$1`,
		fx.queueID).Scan(&state)
	if err != nil || state != "superseded" {
		t.Fatalf("recommendation=%q, expected superseded (%v)", state, err)
	}
}
