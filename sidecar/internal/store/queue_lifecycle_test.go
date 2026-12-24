package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestQueueDecisionHistoryAndCooldown(t *testing.T) {
	ctx, pool := t.Context(), newLifecyclePool(t)
	s := NewActionStore(pool)
	const sql = "ANALYZE public.queue_history"
	id := queueForCard(t, ctx, pool, sql)
	a, err := s.GetByID(ctx, id)
	if err != nil || a == nil || a.Status != "pending" {
		t.Fatalf("new proposal = %+v, %v", a, err)
	}
	fid := a.FindingID
	if ok, err := s.FindingEvidencePresent(ctx, fid); err != nil || !ok {
		t.Fatalf("missing evidence for open finding = %t, %v", ok, err)
	}
	if n, err := s.PendingCount(ctx); err != nil || n != 1 {
		t.Fatalf("pending count = %d, %v", n, err)
	}
	if list, err := s.ListPending(ctx, nil); err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("all pending = %+v, %v", list, err)
	}
	other := 42
	if list, err := s.ListPending(ctx, &other); err != nil || len(list) != 0 {
		t.Fatalf("pending leaked to unrelated database = %+v, %v", list, err)
	}
	list, err := s.ListPendingByFinding(ctx, fid)
	if err != nil || len(list) != 1 || list[0].ProposedSQL != sql {
		t.Fatalf("pending by finding = %+v, %v", list, err)
	}
	if err := s.Reject(ctx, id, 8, "out of scope"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, id, 9, "again"); err == nil {
		t.Fatal("accepted a repeated rejection")
	}
	verifyRejectedCooldown(t, s, fid, sql)
	verifyLedgerLimit(t, s, fid)
	verifyQueueExpiry(t, s)
}

func verifyRejectedCooldown(t *testing.T, s *ActionStore, fid int, sql string) {
	ctx := t.Context()
	if ok, err := s.HasPendingForSQL(ctx, sql); err != nil || ok {
		t.Fatalf("rejected SQL still pending = %t, %v", ok, err)
	}
	if ok, err := s.HasPendingForFinding(ctx, fid); err != nil || ok {
		t.Fatalf("rejected finding still pending = %t, %v", ok, err)
	}
	for _, d := range []time.Duration{-1, 0, time.Hour} {
		want := d > 0
		if ok, err := s.HasRecentlyRejectedForSQL(ctx, sql, d); err != nil || ok != want {
			t.Errorf("SQL cooldown %s = %t, %v", d, ok, err)
		}
		if ok, err := s.HasRecentlyRejectedForFinding(ctx, fid, d); err != nil || ok != want {
			t.Errorf("finding cooldown %s = %t, %v", d, ok, err)
		}
	}
	got, err := s.ListLedgerByFinding(ctx, fid)
	if err != nil || len(got) != 1 || got[0].DecidedBy == nil || *got[0].DecidedBy != 8 ||
		got[0].Reason != "out of scope" || got[0].Status != "rejected" {
		t.Fatalf("first decision was lost = %+v, %v", got, err)
	}
}

func verifyLedgerLimit(t *testing.T, s *ActionStore, fid int) {
	ctx := t.Context()
	const sql = "ANALYZE public.queue_other"
	other, err := s.GetByID(ctx, queueForCard(t, ctx, s.pool, sql))
	if err != nil || other == nil {
		t.Fatalf("second proposal = %+v, %v", other, err)
	}
	if m, err := s.ListLedgerByFindingIDs(ctx, nil); err != nil || m == nil || len(m) != 0 {
		t.Fatalf("empty ledger lookup = %+v, %v", m, err)
	}
	// Tied timestamps force both list paths to use the id as a tie-breaker.
	_, err = s.pool.Exec(ctx, `INSERT INTO sage.action_queue
  (finding_id, proposed_sql, action_risk, status, proposed_at, expires_at)
  SELECT $1, 'ANALYZE public.t'||i, 'safe', 'rejected', now(), now()+interval '1 day'
  FROM generate_series(1,21) g(i) ORDER BY i`, fid)
	if err != nil {
		t.Fatal(err)
	}
	grouped, err := s.ListLedgerByFindingIDs(ctx, []int{fid, other.FindingID, fid})
	second := grouped[other.FindingID]
	if err != nil || len(grouped) != 2 || len(grouped[fid]) != 20 ||
		len(second) != 1 || second[0].ID != other.ID {
		t.Fatalf("ledger sizes %d, %d, %v", len(grouped[fid]), len(second), err)
	}
	got, err := s.ListLedgerByFinding(ctx, fid)
	if err != nil || len(got) != 20 || got[0].ProposedSQL != "ANALYZE public.t21" ||
		got[19].ProposedSQL != "ANALYZE public.t2" {
		t.Fatalf("single ledger rank range = %+v, %v", got, err)
	}
	for i, a := range got {
		if grouped[fid][i].ID != a.ID {
			t.Errorf("inconsistent ledger id at %d", i)
		}
	}
	verifyExecutedLedger(t, s, other)
}

func verifyExecutedLedger(t *testing.T, s *ActionStore, a *QueuedAction) {
	ctx := t.Context()
	if _, err := s.Approve(ctx, a.ID, 7); err != nil {
		t.Fatal(err)
	}
	var logID int64
	err := s.pool.QueryRow(ctx, `INSERT INTO sage.action_log (action_type,sql_executed,finding_id)
  VALUES ('analyze',$1,$2) RETURNING id`, a.ProposedSQL, a.FindingID).Scan(&logID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkExecuted(ctx, a.ID, logID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReadinessOutcome(ctx, a.ID, "expired", "late"); err == nil {
		t.Fatal("late readiness update overwrote execution")
	}
	got, err := s.GetByID(ctx, a.ID)
	if err != nil || got == nil || got.Status != "executed" || got.VerificationStatus != "pending" ||
		got.ActionLogID == nil || *got.ActionLogID != logID {
		t.Fatalf("executed proposal = %+v, %v", got, err)
	}
	remaining, err := s.ListLedgerByFindingIDs(ctx, []int{a.FindingID})
	if err != nil || len(remaining) != 0 {
		t.Fatalf("ledger after execution = %+v, %v", remaining, err)
	}
}

func verifyQueueExpiry(t *testing.T, s *ActionStore) {
	ctx := t.Context()
	pending := queueForCard(t, ctx, s.pool, "ANALYZE public.overdue")
	failed := queueForCard(t, ctx, s.pool, "ANALYZE public.failed")
	if _, err := s.Approve(ctx, failed, 8); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkAttemptFailed(ctx, failed, "timeout", time.Hour); err != nil {
		t.Fatal(err)
	}
	a, err := s.GetByID(ctx, failed)
	if err != nil || a == nil || a.Status != "failed" || a.AttemptCount != 1 ||
		a.FailureFingerprint == "" ||
		a.CooldownUntil == nil || a.LastAttemptAt == nil || !a.CooldownUntil.After(*a.LastAttemptAt) {
		t.Fatalf("failed attempt = %+v, %v", a, err)
	}
	_, err = s.pool.Exec(ctx, `UPDATE sage.action_queue SET expires_at=now()
  WHERE id IN ($1,$2)`, pending, failed)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireStale(ctx); err != nil || n != 1 {
		t.Fatalf("pending expiry = %d, %v", n, err)
	}
	if n, err := s.MarkExpiredByReadiness(ctx); err != nil || n != 1 {
		t.Fatalf("readiness expiry = %d, %v", n, err)
	}
	a, err = s.GetByID(ctx, failed)
	if err != nil || a == nil || a.Status != "expired" || a.Reason != "action proposal expired" {
		t.Fatalf("expired failed attempt = %+v, %v", a, err)
	}
}

func TestScheduledDecisionFromWindowToUncertainResult(t *testing.T) {
	ctx, pool := t.Context(), newLifecyclePool(t)
	s := NewActionStore(pool)
	const sql = "ANALYZE public.scheduled"
	q, _ := queueRecommendation(t, ctx, pool, sql)
	id := q.queueID
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(time.Hour)
	_, err := s.Schedule(ctx, id, 7, "ANALYZE other", now, nil)
	if !errors.Is(err, ErrNotSchedulable) {
		t.Fatalf("changed SQL = %v", err)
	}
	got, err := s.Schedule(ctx, id, 7, sql, future, nil)
	if err != nil || got == nil || got.Status != "scheduled" || got.RunAfter == nil ||
		!got.RunAfter.Equal(future) || got.ScheduledBy == nil || *got.ScheduledBy != 7 {
		t.Fatalf("scheduled proposal = %+v, %v", got, err)
	}
	if _, err := s.NextDueSchedule(ctx); !errors.Is(err, ErrNoDueSchedule) {
		t.Fatalf("future opening was due = %v", err)
	}
	verifyPendingScheduled(t, s, got)
	verifyCanceledAndStaleWindows(t, s, id, now)
	if _, err := s.Schedule(ctx, id, 9, sql, now.Add(-time.Minute), &future); err != nil {
		t.Fatal(err)
	}
	due, err := s.NextDueSchedule(ctx)
	if err != nil || due == nil || due.ID != id || due.Status != "scheduled" {
		t.Fatalf("due read claimed the row = %+v, %v", due, err)
	}
	verifyConcurrentScheduleClaims(t, s, id)
	saved, err := s.RecommendationDecision(ctx, q.rec.ID, q.rec.Revision)
	if err != nil || saved == nil || saved.ID != id || saved.DecidedBy == nil ||
		*saved.DecidedBy != 9 {
		t.Fatalf("durable decision = %+v, %v", saved, err)
	}
	got, err = s.RecommendationDecision(ctx, q.rec.ID, q.rec.Revision+1)
	if err != nil || got != nil {
		t.Fatalf("incorrect revision recovered = %+v, %v", got, err)
	}
	verifyUncertainTransition(t, s, id)
}

func verifyPendingScheduled(t *testing.T, s *ActionStore, a *QueuedAction) {
	ctx := t.Context()
	list, err := s.ListScheduled(ctx)
	if err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("scheduled = %+v, %v", list, err)
	}
	if n, err := s.PendingCount(ctx); err != nil || n != 0 {
		t.Fatalf("pending count = %d, %v", n, err)
	}
	if ok, err := s.HasPendingForFinding(ctx, a.FindingID); err != nil || !ok {
		t.Fatalf("scheduled finding not deduplicated = %t, %v", ok, err)
	}
	if ok, err := s.HasPendingForSQL(ctx, a.ProposedSQL); err != nil || !ok {
		t.Fatalf("scheduled SQL not deduplicated = %t, %v", ok, err)
	}
}

func verifyCanceledAndStaleWindows(t *testing.T, s *ActionStore, id int, now time.Time) {
	ctx := t.Context()
	got, err := s.Unschedule(ctx, id, 8)
	if err != nil || got == nil || got.Status != "pending" ||
		got.ScheduledBy != nil || got.RunAfter != nil ||
		got.ScheduledAt != nil || !strings.Contains(got.Reason, "8") {
		t.Fatalf("unschedule = %+v, %v", got, err)
	}
	if _, err := s.Unschedule(ctx, id, 8); !errors.Is(err, ErrNotScheduled) {
		t.Fatalf("replayed cancellation = %v", err)
	}
	if _, err := s.Schedule(ctx, id, 7, "", now, nil); err != nil {
		t.Fatal(err)
	}
	got, err = s.ReturnScheduledToPending(ctx, id, "gate withheld")
	if err != nil || got == nil || got.ScheduledBy == nil ||
		*got.ScheduledBy != 7 || got.RunAfter != nil ||
		got.Reason != "gate withheld" || got.Status != "pending" {
		t.Fatalf("gate return lost provenance = %+v, %v", got, err)
	}
	closed := now.Add(-time.Hour)
	if _, err := s.Schedule(ctx, id, 7, "", now.Add(-2*time.Hour), &closed); err != nil {
		t.Fatal(err)
	}
	stale, err := s.ReturnStaleSchedules(ctx)
	if err != nil || len(stale) != 1 || stale[0].ID != id || stale[0].Status != "pending" ||
		!strings.Contains(stale[0].Reason, "window closed") || stale[0].WindowClosesAt != nil {
		t.Fatalf("stale schedule = %+v, %v", stale, err)
	}
}

func verifyConcurrentScheduleClaims(t *testing.T, s *ActionStore, id int) {
	ctx := t.Context()
	type result struct {
		a   *QueuedAction
		err error
	}
	ch := make(chan result, 2)
	for range 2 {
		go func() { got, err := s.ClaimDueSchedule(ctx, id); ch <- result{got, err} }()
	}
	wins := 0
	for range 2 {
		r := <-ch
		if errors.Is(r.err, ErrNoDueSchedule) && r.a == nil {
			continue
		}
		if r.err != nil || r.a == nil || r.a.Status != "approved" || r.a.ID != id ||
			r.a.DecidedBy == nil ||
			*r.a.DecidedBy != 9 || r.a.WindowClosesAt != nil || r.a.RunAfter != nil {
			t.Errorf("claim result = %+v, %v", r.a, r.err)
			continue
		}
		wins++
	}
	if wins != 1 {
		t.Fatalf("winning claims = %d", wins)
	}
}

func verifyUncertainTransition(t *testing.T, s *ActionStore, id int) {
	ctx := t.Context()
	if err := s.MarkUncertain(ctx, id, "executed"); err == nil {
		t.Fatal("accepted executed as uncertain")
	}
	if err := s.MarkUncertain(ctx, id, "indeterminate"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkUncertain(ctx, id, "executed_but_unrecorded"); err == nil {
		t.Fatal("second transition overwrote uncertainty")
	}
	got, err := s.GetByID(ctx, id)
	if err != nil || got == nil || got.Status != "indeterminate" ||
		got.VerificationStatus != got.Status ||
		got.AttemptCount != 1 || got.LastAttemptAt == nil || got.CooldownUntil != nil {
		t.Fatalf("indeterminate outcome = %+v, %v", got, err)
	}
}

func queueCallError[T any](_ T, err error) error { return err }

func TestCanceledQueueReadsAndTransitions(t *testing.T) {
	pool, live := recStorePool(t)
	s := NewActionStore(pool)
	const sql = "ANALYZE public.canceled_queue"
	id := queueForCard(t, live, pool, sql)
	ctx, cancel := context.WithCancel(live)
	cancel()
	for op, err := range map[string]error{
		"count":            queueCallError(s.PendingCount(ctx)),
		"pending":          queueCallError(s.ListPending(ctx, nil)),
		"scoped":           queueCallError(s.ListPending(ctx, &id)),
		"by finding":       queueCallError(s.ListPendingByFinding(ctx, id)),
		"ledger":           queueCallError(s.ListLedgerByFinding(ctx, id)),
		"grouped":          queueCallError(s.ListLedgerByFindingIDs(ctx, []int{id})),
		"evidence":         queueCallError(s.FindingEvidencePresent(ctx, id)),
		"finding":          queueCallError(s.HasPendingForFinding(ctx, id)),
		"sql":              queueCallError(s.HasPendingForSQL(ctx, sql)),
		"rejected finding": queueCallError(s.HasRecentlyRejectedForFinding(ctx, id, time.Hour)),
		"rejected sql":     queueCallError(s.HasRecentlyRejectedForSQL(ctx, sql, time.Hour)),
		"due":              queueCallError(s.NextDueSchedule(ctx)),
		"claim":            queueCallError(s.ClaimDueSchedule(ctx, id)),
		"stale":            queueCallError(s.ReturnStaleSchedules(ctx)),
		"schedule":         queueCallError(s.Schedule(ctx, id, 7, sql, time.Now(), nil)),
		"cancel":           queueCallError(s.Unschedule(ctx, id, 7)),
		"list":             queueCallError(s.ListScheduled(ctx)),
		"decision":         queueCallError(s.RecommendationDecision(ctx, 1, 1)),
		"uncertain":        s.MarkUncertain(ctx, id, "indeterminate"),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled %s = %v", op, err)
		}
	}
	got, err := s.GetByID(live, id)
	if err != nil || got == nil || got.Status != "pending" ||
		got.AttemptCount != 0 || got.ScheduledBy != nil {
		t.Fatalf("after canceled writes = %+v, %v", got, err)
	}
}
