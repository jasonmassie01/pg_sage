package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

func TestVacuumProofPreRestartStampCannotHidePressure(t *testing.T) {
	h, r := proofInputs()
	previous := r.epoch.Add(-time.Hour)
	r.lastVacuum = &previous
	c := assessVacuum(h, r)
	if c.State != "current_pressure" || c.LastVacuumAt != nil || c.DeadRows == nil ||
		*c.DeadRows != 3200 {
		t.Fatalf("old vacuum hid fresh pressure %+v", c)
	}
	r.dead = 0
	c = assessVacuum(h, r)
	if c.State != "below_threshold" || c.LastVacuumAt != nil {
		t.Fatalf("old vacuum counted as a fresh resolution %+v", c)
	}
}

func TestVacuumProofSafeErrorsAndFollowThrough(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{pgx.ErrNoRows, "binding"},
		{context.DeadlineExceeded, "timed out"},
		{&pgconn.PgError{Code: "42501", Message: "PRIVATE"}, "role"},
		{&pgconn.PgError{Code: "55P03", Message: "PRIVATE"}, "timed out"},
		{&pgconn.PgError{Code: "57014", Message: "PRIVATE"}, "timed out"},
		{errors.New("PRIVATE"), "unavailable"},
	} {
		got := vacuumError(tc.err)
		if strings.Contains(got, "PRIVATE") || !strings.Contains(got, tc.want) {
			t.Errorf("unsafe or vague explanation %q", got)
		}
	}
	enabled := true
	steps := map[string]string{
		"changed_identity": "fresh history", "changed_epoch": "reset",
		"resolved_since": "other rising", "active": "finish", "blocked": "lock queue",
		"below_threshold": "next estimate", "current_pressure": "worker", "unknown": "statistics",
	}
	for state, word := range steps {
		got := vacuumNext(&VacuumCheck{State: state, Automatic: &enabled})
		if !strings.Contains(got, word) {
			t.Errorf("%s next step %q", state, got)
		}
	}
	enabled = false
	got := vacuumNext(&VacuumCheck{State: "current_pressure", Automatic: &enabled})
	if !strings.Contains(got, "owns cleanup") {
		t.Errorf("disabled policy %s", got)
	}
}

func TestVacuumProofMissingScopeOrCorruptEvidence(t *testing.T) {
	e, p, _ := vacuumPack(t)
	var av workpack.Autovacuum
	if err := json.Unmarshal(p.File("autovacuum.json"), &av); err != nil {
		t.Fatal(err)
	}
	s := vacuumSignal(av)
	checkUnusableExamples(t, e, p, av, s)
	ctx := t.Context()
	// Losing the lease is a hard failure, unavailable statistics are optional.
	stale := *e
	stale.Revision++
	if err := stale.checkVacuum(ctx, p, av, &s); !errors.Is(err, ErrFence) {
		t.Fatalf("stale owner collected a comparison %v", err)
	}
	_, err := e.Pool.Exec(ctx, `UPDATE sage.review_investigation SET history_id=999
       WHERE run_id=$1`, e.RunID)
	if err != nil {
		t.Fatal(err)
	}
	calls := e.Calls
	err = e.checkVacuum(ctx, p, av, &s)
	if err != nil || s.Current == nil || s.Current.State != "unknown" || s.Current.DeadRows != nil ||
		!strings.Contains(s.Current.Detail, "binding") || e.Calls != calls-1 {
		t.Fatalf("cross-member signal or lost history %+v %v", s, err)
	}
}

func checkUnusableExamples(t *testing.T, e *episode, p *workpack.Pack, av workpack.Autovacuum,
	s Signal) {
	t.Helper()
	for i := range 4 {
		var copyOf workpack.Autovacuum
		data, err := json.Marshal(av)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &copyOf); err != nil {
			t.Fatal(err)
		}
		f := &copyOf.Tables[0]
		switch i {
		case 0:
			f.ID = "other"
		case 1:
			f.Table = "other.schema.table"
		case 2:
			f.DeadTuples[len(f.DeadTuples)-1] = nil
		case 3:
			f.History.First = p.Window.From.Add(-time.Hour)
		}
		if h := e.vacuumTarget(p, copyOf, &s); h.oid != 0 {
			t.Fatalf("unverified example %d %+v", i, h)
		}
	}
}

func TestVacuumProofBusyWorkersKeepBudget(t *testing.T) {
	e, p, _ := vacuumPack(t)
	var av workpack.Autovacuum
	if err := json.Unmarshal(p.File("autovacuum.json"), &av); err != nil {
		t.Fatal(err)
	}
	// No parallel tests here. Saturate slots used by real review readers.
	for range cap(reviewReadSlots) {
		select {
		case reviewReadSlots <- struct{}{}:
			defer func() { <-reviewReadSlots }()
		default:
			t.Fatal("a prior reader leaked a slot")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	s := vacuumSignal(av)
	calls := e.Calls
	err := e.checkVacuum(ctx, p, av, &s)
	if err != nil || ctx.Err() != nil || e.Calls != calls || s.Current == nil ||
		s.Current.State != "unknown" || !strings.Contains(s.Current.Detail, "busy") {
		t.Fatalf("optional read queued or spent scarce calls %+v %v", s.Current, err)
	}
	var remaining int
	err = e.Pool.QueryRow(t.Context(), `SELECT remaining_calls FROM sage.review_investigation
        WHERE run_id=$1`, e.RunID).Scan(&remaining)
	if err != nil || remaining != calls {
		t.Fatalf("budget changed while busy %d/%d %v", remaining, calls, err)
	}
}

func TestVacuumProofLockTimeoutAndRelease(t *testing.T) {
	e, p, h := vacuumPack(t)
	var av workpack.Autovacuum
	if err := json.Unmarshal(p.File("autovacuum.json"), &av); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, e.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(ctx, `BEGIN; SET LOCAL lock_timeout='1s';
        SET LOCAL idle_in_transaction_session_timeout='7s';
        LOCK TABLE sage.review_run IN ACCESS EXCLUSIVE MODE`)
	if err != nil {
		t.Fatal(err)
	}
	e.Config.Safety.QueryTimeoutMs, e.Config.Safety.LockTimeoutMs = 8000, 6000
	_, err = e.readVacuum(ctx, h)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("expected bounded lock timeout, got %v", err)
	}
	s, calls := vacuumSignal(av), e.Calls
	err = e.checkVacuum(ctx, p, av, &s)
	if err != nil || s.State != "rising" || e.Calls != calls-1 || s.Current == nil ||
		s.Current.State != "unknown" || !strings.Contains(s.Current.Detail, "timed out") ||
		s.Current.DeadRows != nil || len(reviewReadSlots) != 0 {
		t.Fatalf("lock changed history, evidence or slots %+v %v", s, err)
	}
	if _, err := conn.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	row, err := e.readVacuum(ctx, h)
	if err != nil || !row.identity || row.base != 9 || row.scale != 0.25 {
		t.Fatalf("failed to recover after lock %+v %v", row, err)
	}
	checkCancelledAdmission(t, e, p, av)
}

func checkCancelledAdmission(t *testing.T, e *episode, p *workpack.Pack, av workpack.Autovacuum) {
	t.Helper()
	for range cap(reviewReadSlots) {
		select {
		case reviewReadSlots <- struct{}{}:
			defer func() { <-reviewReadSlots }()
		default:
			t.Fatal("previous slot still held after lock release")
		}
	}
	s, calls := vacuumSignal(av), e.Calls
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := e.checkVacuum(ctx, p, av, &s)
	if !errors.Is(err, context.Canceled) || e.Calls != calls || s.Current == nil ||
		s.Current.State != "unknown" || s.Current.DeadRows != nil {
		t.Fatalf("cancellation lost or call spent %+v %v", s, err)
	}
}
