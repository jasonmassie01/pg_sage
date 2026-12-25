//go:build integration

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

// Unlike the short ANALYZE wait, a build leaves a visible but unusable
// catalog entry while it waits. Never report this state as completion.
func indexWaitCard(t *testing.T) *cardFixture {
	t.Helper()
	f := newCardFixture(t)
	p, err := fleet.OpenPools(t.Context(), f.pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	f.exec.WithPools(executor.Pools{Control: p.Control, Lease: p.Lease, Change: p.Change})
	name := f.table + "_build"
	f.sql = "CREATE INDEX CONCURRENTLY " + name + " ON public." + f.table + " (id)"
	undo := "DROP INDEX CONCURRENTLY IF EXISTS public." + name
	err = f.pool.QueryRow(t.Context(), `INSERT INTO sage.findings (category, severity,
        object_type, object_identifier, title, detail, recommendation, recommended_sql,
        rollback_sql, status) VALUES ('missing_fk_index','warning','table',$1,
        'Index missing','{}','Add an index',$2,$3,'open') RETURNING id`,
		"public."+f.table, f.sql, undo).Scan(&f.findingID)
	if err != nil {
		t.Fatal(err)
	}
	meta := store.ActionProposalMetadata{
		ActionType: "create_index_concurrently", PolicyDecision: "queue_approval",
	}
	f.queueID, err = store.NewActionStore(f.pool).ProposeWithMetadata(
		t.Context(), nil, f.findingID, f.sql, undo, "moderate", meta)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestChangeProgressHundredSecondIndex(t *testing.T) {
	f := indexWaitCard(t)
	h := f.router(t, operatorUser())
	body := map[string]any{"card_hash": f.cardHash(t)}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	table := pgx.Identifier{"public", f.table}.Sanitize()
	if _, err = tx.Exec(t.Context(), "UPDATE "+table+" SET id=id WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	code, b := cardCall(t, h, "POST", startURL(f), body)
	if code != 202 || b["label"] != "Working" || time.Since(before) >= 2*time.Second {
		t.Fatalf("start: %d %v after %v", code, b, time.Since(before))
	}
	time.Sleep(100 * time.Second)
	code, b = cardCall(t, h, "GET", changeURL(f), nil)
	if code != 200 || b["label"] != "Working" || b["action_log_id"] != nil || b["finished_at"] != nil {
		t.Fatalf("waiting: %d %v", code, b)
	}
	checkWaitIndex(t, f, false)
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitChange(t, f)
	checkWaitIndex(t, f, true)
	if code, b = cardCall(t, h, "POST", startURL(f), body); code != 409 || f.executions(t) != 1 {
		t.Fatalf("duplicate: %d %v", code, b)
	}
}

func checkWaitIndex(t *testing.T, f *cardFixture, want bool) {
	t.Helper()
	var valid bool
	err := f.pool.QueryRow(t.Context(), `SELECT indisready AND indisvalid
        FROM pg_index WHERE indexrelid=to_regclass($1) AND indrelid=to_regclass($2)`,
		"public."+f.table+"_build", "public."+f.table).Scan(&valid)
	if err != nil || valid != want {
		t.Fatalf("valid=%t expected=%t error=%v", valid, want, err)
	}
}

// A role allowed to read the fixture cannot create an index. A slow
// receipt must keep the server's original refusal, never a retry or a
// restart diagnosis. The role is local to the action connections.
func TestChangeDeniedBuildReceipt(t *testing.T) {
	checkDeniedBuildReceipt(t, 11*time.Second)
}

func checkDeniedBuildReceipt(t *testing.T, delay time.Duration) {
	t.Helper()
	f := indexWaitCard(t)
	pc := f.pool.Config()
	pc.ConnConfig.RuntimeParams["role"] = "pg_read_all_data"
	p, err := pgxpool.NewWithConfig(t.Context(), pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	f.exec.WithActionPool(p)
	h := f.router(t, operatorUser())
	body := map[string]any{"card_hash": f.cardHash(t)}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err = tx.Exec(t.Context(), "LOCK TABLE sage.action_log IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	code, b := cardCall(t, h, "POST", startURL(f), body)
	if code != 202 || b["label"] != "Working" {
		t.Fatalf("start: %d %v", code, b)
	}
	waitForBlockedWriter(t, f)
	time.Sleep(delay)
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := store.NewActionStore(f.pool)
	for until := time.Now().Add(15 * time.Second); ; {
		c, err := s.Change(t.Context(), f.queueID)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status == "failed" && c.Code == "no_access" && strings.Contains(c.Detail, "42501") {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("lost permission refusal: %+v", c)
		}
		time.Sleep(100 * time.Millisecond)
	}
	assertDeniedAttempt(t, f)
}

func assertDeniedAttempt(t *testing.T, f *cardFixture) {
	t.Helper()
	var recorded bool
	err := f.pool.QueryRow(t.Context(), `SELECT a.state='failed' AND q.action_log_id=a.action_id
        AND to_regclass($2) IS NULL FROM sage.action_queue q JOIN sage.execution_attempt a
        ON a.finding_id=q.finding_id WHERE q.id=$1`, f.queueID, "public."+f.table+"_build",
	).Scan(&recorded)
	if err != nil || !recorded || f.executions(t) != 1 {
		t.Fatalf("recorded=%v count=%d error=%v", recorded, f.executions(t), err)
	}
}
