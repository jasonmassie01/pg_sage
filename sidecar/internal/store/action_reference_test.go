package store

import (
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// Simulate the row changing between the card read and UPDATE. The SQL
// still matches, but a new recovery target, prior state or term needs consent.
func TestApprovalBindsEntireProposal(t *testing.T) {
	pool, ctx := recStorePool(t)
	s := NewActionStore(pool)
	id := queueForCard(t, ctx, pool, "ANALYZE public.action_ref")
	q, err := s.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	expected := WithExpectedProposal(ctx, q.ProposalRef())
	_, err = pool.Exec(ctx, `UPDATE sage.action_queue SET precondition_hash='changed'
        WHERE id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ApproveExpecting(expected, id, 3, q.ProposedSQL)
	if !errors.Is(err, recommendation.ErrRevised) {
		t.Fatalf("stale immediate approval: %v", err)
	}
	_, err = s.Schedule(expected, id, 3, q.ProposedSQL, time.Now().Add(time.Hour), nil)
	if !errors.Is(err, recommendation.ErrRevised) {
		t.Fatalf("stale scheduled approval: %v", err)
	}
	q, err = s.GetByID(ctx, id)
	if err != nil || q.Status != "pending" || q.DecidedBy != nil || q.ScheduledBy != nil {
		t.Fatalf("partial approval leaked: %+v %v", q, err)
	}
	refreshed := WithExpectedProposal(ctx, q.ProposalRef())
	approved, err := s.Approve(refreshed, id, 3)
	if err != nil || approved.Status != "approved" || approved.PreconditionHash != "changed" {
		t.Fatalf("fresh decision: %+v %v", approved, err)
	}
}

// The reference has no shared state. Concurrency is covered by the DB
// single-use decision and concurrent claim tests.
func TestProposalRefSensitiveFields(t *testing.T) {
	q := QueuedAction{ID: 3, FindingID: 4, ActionType: "analyze_table",
		ProposedSQL: "ANALYZE public.t"}
	ref := q.ProposalRef()
	if ref.Kind != "finding" || ref.ID != 4 || ref.QueueID != 3 {
		t.Fatalf("ref=%+v", ref)
	}
	recID := int64(42)
	revision := 2
	for _, edit := range []func(*QueuedAction){
		func(a *QueuedAction) { a.Guardrails = []string{"single database"} },
		func(a *QueuedAction) { a.ProposedVia = "agent" },
		func(a *QueuedAction) { a.RollbackSQL = "REINDEX TABLE public.t" },
		func(a *QueuedAction) { a.ExpiresAt = time.Now() },
		func(a *QueuedAction) { a.DatabaseID = &revision },
		func(a *QueuedAction) { a.RecommendationID = &recID; a.RecommendationRevision = &revision },
		func(a *QueuedAction) { a.RevertsActionID = &recID },
		func(a *QueuedAction) { a.PrincipalID = "changed" },
	} {
		copy := q
		edit(&copy)
		if copy.ProposalRef() == ref {
			t.Errorf("change ignored: %+v", copy)
		}
	}
}

// A restore card names its drop as restore_dropped_index:action:<id>. Only
// a positive id under that prefix is a recovery reference; any other key
// names no action (ID 0), so every recovery check, which compares it with
// a positive source action, refuses the card.
func TestProposalRefMalformedRestoreKey(t *testing.T) {
	card := func(key string) QueuedAction {
		return QueuedAction{ID: 9, FindingID: 4, ActionType: "restore_dropped_index",
			IdentityKey: key, ProposedSQL: "CREATE INDEX i ON public.t (a)"}
	}
	if ref := card("restore_dropped_index:action:17").ProposalRef(); ref.Kind != "recovery" ||
		ref.ID != 17 {
		t.Fatalf("well-formed restore key: %+v", ref)
	}
	for _, key := range []string{"", "restore_dropped_index:action:", "17",
		"restore_dropped_index:action:abc", "restore_dropped_index:action:-17",
		"restore_dropped_index:action:0", "restore_dropped_index:action:99999999999999999999",
		"restore_dropped_index:action:17x"} {
		if ref := card(key).ProposalRef(); ref.Kind != "recovery" || ref.ID != 0 {
			t.Errorf("identity key %q: ref %+v, want a recovery naming no action", key, ref)
		}
	}
}
