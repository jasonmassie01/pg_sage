package upgradecheck

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Keep proof diagnostics limited to counters and identity on the synthetic database.
func reportUpgradeProof(t *testing.T, d liveDB) {
	t.Helper()
	if !t.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := d.pool.Query(ctx, `SELECT a.id,coalesce(o.verdict,''),
		coalesce(o.reason,'') || ' action=' || coalesce(a.outcome,''),
		coalesce(a.before_state->>'analyze_execution','') FROM sage.action_log a
		LEFT JOIN sage.action_outcome o ON o.action_log_id=a.id
		WHERE a.action_type='analyze' ORDER BY a.id DESC LIMIT 3`)
	if err != nil {
		t.Logf("query aggregate proof: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var v, reason, counters string
		if err := rows.Scan(&id, &v, &reason, &counters); err != nil {
			t.Logf("read proof: %v", err)
			return
		}
		t.Logf("receipt %d %s %s %s", id, v, reason, counters)
	}
	if err := rows.Err(); err != nil {
		t.Logf("list receipts: %v", err)
	}
}

// A single executor can reach several consecutive tables inside one
// statistics flush interval. A real completed step needs its own proof.
func TestPostUpgradeDB_ManyTablesOnOnePool(t *testing.T) {
	d := postUpgradeFixture(t)
	addMeasuredTables(t, d)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if len(p.Steps) != 11 {
		t.Fatalf("expected ten statistics steps and one rebuild: %d", len(p.Steps))
	}
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	u.ticks(t, 50)
	got := u.plan(t, p.ID)
	for _, s := range got.Steps[:10] {
		if s.Runtime.State != changeplan.StateKept || s.Runtime.ActionLogID == nil ||
			s.Runtime.Verdict == changeplan.OutcomeUnverifiable {
			t.Fatalf("missing step %d proof: %+v", s.Ordinal, s.Runtime)
		}
	}
	if n := countRows(t, d, `SELECT count(*) FROM sage.action_log
		WHERE action_type='analyze' AND before_state#>>'{analyze_execution,verified}'='true'`); n != 10 {
		t.Fatalf("verified manual executions %d, want 10", n)
	}
}

// A lower modification counter proves refresh, never faster application queries.
func TestPostUpgradeDB_RefreshIsNotAWorkloadGain(t *testing.T) {
	d := postUpgradeFixture(t)
	waitModified(t, d, "public.notes", 500)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	u.ticks(t, 2)
	if r := u.plan(t, p.ID).Steps[0].Runtime; r.State != changeplan.StateJudging || r.Verdict != "" {
		t.Fatalf("second tick should start judgment: %+v", r)
	}
	u.ticks(t, 1)
	got := u.plan(t, p.ID).Steps[0].Runtime
	if got.State != changeplan.StateKept || got.Verdict != changeplan.OutcomeInconclusive ||
		got.ActionLogID == nil {
		t.Fatalf("expected only a verified execution, workload unknown: %+v", got)
	}
	if n := countRows(t, d, `SELECT count(*) FROM sage.action_outcome
        WHERE action_log_id=$1 AND verdict='improved'`, got.ActionLogID); n != 1 {
		t.Fatalf("expected one measured counter drop, got %d", n)
	}
	requireAnalyzeCount(t, d, "public.notes", 1)
}

func addMeasuredTables(t *testing.T, d liveDB) {
	t.Helper()
	tx, err := d.pool.Begin(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	b, err := loadBrief(d.ctx, tx, d.name, d.major)
	if err != nil || b == nil {
		t.Fatalf("read test brief: %v", err)
	}
	for i := range 8 {
		table := fmt.Sprintf("more%d", i)
		name := pgx.Identifier{"public", table}.Sanitize()
		sql := "CREATE TABLE " + name + " WITH (autovacuum_enabled=false) AS SELECT 1 AS i"
		if _, err = tx.Exec(d.ctx, sql); err != nil {
			t.Fatal(err)
		}
		b.QueryTime.Items = append(b.QueryTime.Items, TableShare{
			Table: "public." + table, QueryIDs: []int64{int64(i + 14)}, Share: 0.01})
	}
	b.QueryTime.Total = len(b.QueryTime.Items)
	if err = tx.Commit(d.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := StoreBrief(d.ctx, d.pool, *b); err != nil {
		t.Fatal(err)
	}
}

func TestPostUpgradeDB_WeakOrNegativeEvidenceNeverFreesDependents(t *testing.T) {
	for name, change := range map[string]string{
		"missing": `UPDATE sage.action_log SET before_state=before_state-'analyze_execution'
			WHERE id=$1`,
		"wrong record": `UPDATE sage.action_log SET before_state=jsonb_set(
			before_state,'{analyze_execution,before,table_oid}','1') WHERE id=$1`,
		"lost intent": `UPDATE sage.execution_attempt SET pre_state=pre_state-'plan_proposal'
			WHERE action_id=$1`,
		"failed lifecycle": `UPDATE sage.action_log SET outcome='failed' WHERE id=$1`,
		"replaced intent": `UPDATE sage.execution_attempt SET operation='ANALYZE public.other'
            WHERE action_id=$1`,
		"regression": `UPDATE sage.action_outcome SET verdict='regressed' WHERE action_log_id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			d := postUpgradeFixture(t)
			waitModified(t, d, "public.notes", 500)
			u := newUpgradeEngine(t, d)
			p := proposeUpgrade(t, d, u)
			if len(p.Steps) != 3 || p.RefreshCount() != 2 {
				t.Fatalf("expected two statistics steps and one rebuild, got %+v", p.Steps)
			}
			d.exec(t, "ANALYZE public.notes")
			waitModifiedAtMost(t, d, "public.notes", 0)
			if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
				t.Fatal(err)
			}
			before := filenode(t, d, "public.notes_a")
			u.ticks(t, 1)
			action := u.plan(t, p.ID).Steps[0].Runtime.ActionLogID
			tag, err := d.pool.Exec(d.ctx, change, action)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("change proof: %v %v", tag, err)
			}
			u.ticks(t, 8)
			got := u.plan(t, p.ID)
			want := changeplan.OutcomeUnverifiable
			if name == "regression" {
				want = changeplan.OutcomeRegressed
			}
			if got.Status != changeplan.StatusHalted || got.Steps[0].Runtime.Verdict != want ||
				got.Steps[1].Runtime.ActionLogID != nil || got.Steps[2].Runtime.ActionLogID != nil ||
				filenode(t, d, "public.notes_a") != before {
				t.Fatalf("wrong proof handling: %s %+v", got.Status, got.Steps[0].Runtime)
			}
			requireAnalyzeCount(t, d, "public.notes", 2)
			requireAnalyzeCount(t, d, "public.orders", 0)
		})
	}
}
