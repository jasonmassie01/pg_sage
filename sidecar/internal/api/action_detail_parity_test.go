package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/verify"
)

func readOffPageAction(t *testing.T, pool *pgxpool.Pool, id int64) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/actions/"+itoa64(id)+"?database=testdb", nil)
	req.SetPathValue("id", itoa64(id))
	w := httptest.NewRecorder()
	actionDetailHandler(phase2MgrWithPool(pool)).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET action %d returned HTTP %d, want 200", id, w.Code)
	}
	var row map[string]any
	if err := json.NewDecoder(w.Body).Decode(&row); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	return row
}

func addDetailCheck(t *testing.T, pool *pgxpool.Pool, id int64, verdict string, done bool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `WITH d AS (
        INSERT INTO sage.decision (feature, intent, verdict, risk_tier, reason, evidence_id)
        VALUES ('index','create_index','execute','safe','test',$4) RETURNING id
    )
    INSERT INTO sage.verification (decision_id, action_log_id, criterion, baseline,
        minimum_samples, next_evaluation_at, hard_deadline_at, verdict, completed_at)
    SELECT id, $1, '{}', '{}', 1, now(), now(), $2, CASE WHEN $3 THEN now() END FROM d`,
		id, verdict, done, fmt.Sprintf("ev-detail-%d-%s-%t", id, verdict, done))
	if err != nil {
		t.Fatalf("record %s check: %v", verdict, err)
	}
}

// No parallel subtests. Each step reads a newer durable check on the same action.
func TestActionDetailMatchesLedgerVerification(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	cleanLedgerTables(t, pool, ctx)
	id := insertLedgerLogRow(t, pool, ctx, "success")
	for _, step := range []struct {
		verdict string
		done    bool
		want    string
	}{
		{"", false, "applied"},
		{"pending", false, "pending"},
		{"success", false, "pending"},
		{"success", true, "verified"},
		{"failed", true, "failed"},
		{"unverifiable", true, "inconclusive"},
		{"revert", true, "reverted"},
	} {
		if step.verdict != "" {
			addDetailCheck(t, pool, id, step.verdict, step.done)
		}
		row := readOffPageAction(t, pool, id)
		if row["verification_status"] != step.want || row["action_risk"] != "safe" {
			t.Errorf("status=%v risk=%v, want %s safe", row["verification_status"],
				row["action_risk"], step.want)
		}
		if row["verification_outcome"] != nil || (row["verification_completed_at"] != nil) != step.done {
			t.Errorf("unexpected measurement or completion time for %q", step.verdict)
		}
		rows := getLedger(t, pool)["actions"].([]any)
		if len(rows) != 1 {
			t.Fatalf("got %d actions, want 1", len(rows))
		}
		listed := rows[0].(map[string]any)
		for _, key := range []string{"id", "record_kind", "action_risk", "verification_status",
			"verification_verdict", "verification_completed_at"} {
			if row[key] != listed[key] {
				t.Errorf("detail %s=%v, ledger=%v", key, row[key], listed[key])
			}
		}
	}
}

func TestActionDetailLegacyVerification(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	cleanLedgerTables(t, pool, ctx)
	id := insertLedgerLogRow(t, pool, ctx, "success")
	recordTestOutcome(t, pool, ctx, id, verify.OutcomeImproved)
	if _, err := pool.Exec(ctx, `UPDATE sage.action_log
        SET sql_executed='DROP INDEX idx_l' WHERE id=$1`, id); err != nil {
		t.Fatalf("set moderate risk example: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`ALTER TABLE sage.verification RENAME TO detail_old_checks`); err != nil {
		t.Fatalf("hide verification: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx,
			`ALTER TABLE sage.detail_old_checks RENAME TO verification`); err != nil {
			t.Errorf("restore verification: %v", err)
		}
	})
	row := readOffPageAction(t, pool, id)
	if row["action_risk"] != "moderate" || row["verification_status"] != nil {
		t.Errorf("legacy risk=%v status=%v, want moderate and absent",
			row["action_risk"], row["verification_status"])
	}
	assertServedOutcome(t, row, verify.OutcomeImproved)
}

func TestActionDetailErrors(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	row, err := queryActionByID(ctx, pool, "-1")
	if !errors.Is(err, pgx.ErrNoRows) || row != nil {
		t.Fatalf("missing id: err=%v row present=%t", err, row != nil)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	row, err = queryActionByID(stopped, pool, "1")
	if !errors.Is(err, context.Canceled) || row != nil {
		t.Fatalf("canceled read: err=%v row present=%t", err, row != nil)
	}
}
