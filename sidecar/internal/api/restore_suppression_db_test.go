package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/drill"
	"github.com/pg-sage/sidecar/internal/notify"
)

type drillPages int

func (p *drillPages) Dispatch(_ context.Context, _ notify.Event) error {
	(*p)++
	return nil
}

// The scheduler serializes a database's runs. Keep notification transitions deterministic.
// The existing concurrent route case exercises simultaneous readers.
func TestRestoreEvidenceMuted(t *testing.T) {
	for _, scenario := range []string{"recover", "another_failure", "timed_retry"} {
		t.Run(scenario, func(t *testing.T) { checkMutedRestore(t, scenario) })
	}
}

func checkMutedRestore(t *testing.T, scenario string) {
	mgr, _, reads := drillFleet(t, "rds_restore")
	inst := mgr.GetInstance("orders")
	ctx := t.Context()
	pool := inst.Pool
	var sent drillPages
	fail := drillFail(inst.Name, drillNow.Add(-time.Hour))
	fail.Failure = "Could not write restore history."
	if err := drill.ReportResult(ctx, pool, &sent, fail); err != nil || sent != 1 {
		t.Fatalf("opening failure reported %d pages, err %v", sent, err)
	}
	id := muteRestore(t, pool, scenario == "timed_retry")
	expect := func(want string, count int) {
		t.Helper()
		history, rec, err := reads.read(ctx, inst, 20, drillNow.Add(time.Hour))
		if err != nil || rec.Status != want || len(history) != count || rec.NextRestore != nil ||
			rec.LastPass == nil || (want == drill.RecoverFailed && rec.Reason == "") {
			t.Errorf("want %s with %d rows, got %s with %d, err %v",
				want, count, rec.Status, len(history), err)
		}
	}
	expect(drill.RecoverFailed, 2)
	success := drillPass(inst.Name, drillNow, 600)
	stored, err := reads.store(inst).Record(ctx, success)
	if err != nil || stored <= 0 {
		t.Fatalf("new successful drill id %d, err %v", stored, err)
	}
	success.ID = stored
	if err := drill.ReportResult(ctx, pool, &sent, success); err != nil || sent != 1 {
		t.Fatalf("success while muted reported %d total pages, err %v", sent, err)
	}
	expect(drill.RecoverPassed, 3)
	verifyMuted(t, pool, id, "suppressed", true)
	if scenario == "recover" {
		unmuteRestore(t, pool, id)
		expect(drill.RecoverPassed, 3)
		verifyMuted(t, pool, id, "resolved", true)
		return
	}
	fail = drillFail(inst.Name, drillNow.Add(time.Hour))
	fail.Failure = "Could not save the next restore attempt."
	if err := drill.ReportResult(ctx, pool, &sent, fail); err != nil || sent != 1 {
		t.Fatalf("failure while muted reported %d total pages, err %v", sent, err)
	}
	expect(drill.RecoverFailed, 3)
	verifyMutedRetry(t, pool, id, fail.Failure)
	expect(drill.RecoverFailed, 3)
}

func muteRestore(t *testing.T, pool *pgxpool.Pool, timed bool) string {
	t.Helper()
	var id string
	ctx := t.Context()
	err := pool.QueryRow(ctx, `
        SELECT id::text FROM sage.findings
        WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		drill.CategoryFailed, "restore_drill:orders").Scan(&id)
	if err != nil || id == "" {
		t.Fatalf("read initial restore finding id %q, err %v", id, err)
	}
	if err := updateFindingStatus(ctx, pool, id, "open", "suppressed"); err != nil {
		t.Fatal(err)
	}
	if timed {
		tag, err := pool.Exec(ctx, `
            UPDATE sage.findings SET suppressed_until=now()+interval '2 hours' WHERE id=$1`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set mute, changed %d rows, err %v", tag.RowsAffected(), err)
		}
	}
	return id
}

func unmuteRestore(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if err := updateFindingStatus(t.Context(), pool, id, "suppressed", "open"); err != nil {
		t.Fatal(err)
	}
}

func verifyMuted(t *testing.T, pool *pgxpool.Pool, id, status string, resolved bool) {
	t.Helper()
	var got string
	var closed bool
	err := pool.QueryRow(t.Context(), `
        SELECT status, resolved_at IS NOT NULL FROM sage.findings WHERE id=$1`, id).
		Scan(&got, &closed)
	if err != nil || got != status || closed != resolved {
		t.Errorf("want %s resolved=%t, got %s resolved=%t, err %v",
			status, resolved, got, closed, err)
	}
}

func verifyMutedRetry(t *testing.T, pool *pgxpool.Pool, id, reason string) {
	t.Helper()
	verifyMuted(t, pool, id, "suppressed", false)
	var latest string
	err := pool.QueryRow(t.Context(), `
        SELECT detail->>'failure' FROM sage.findings WHERE id=$1`, id).Scan(&latest)
	if err != nil || latest != reason {
		t.Errorf("latest failure replaced by stale details, err %v", err)
	}
	unmuteRestore(t, pool, id)
	verifyMuted(t, pool, id, "open", false)
}
