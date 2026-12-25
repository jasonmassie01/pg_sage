package recommendation

import (
	"errors"
	"testing"
	"time"
)

func TestAnalyzeProofOnlyThePhysicalTargetRevisesAnApproval(t *testing.T) {
	p := baseProposal()
	p.ForwardSQL, p.InverseSQL = "ANALYZE public.orders", ""
	p.Category = "stale_statistics"
	p.Evidence = nil
	legacy := ContentHash(p)
	p.Evidence = map[string]any{"n_live_tup": 90000}
	if ContentHash(p) != legacy {
		t.Fatal("legacy metrics changed approval content")
	}
	p.Evidence["analyze_relid"] = uint32(4294967295)
	bound := ContentHash(p)
	if legacy == bound {
		t.Fatal("the first physical binding retained an unbound approval")
	}
	p.Evidence = map[string]any{"analyze_relid": float64(4294967295), "n_live_tup": 100000}
	if ContentHash(p) != bound {
		t.Fatal("JSON roundtrip or fresh row count revised approval")
	}
	p.Evidence["analyze_relid"] = uint32(11)
	if ContentHash(p) == bound {
		t.Fatal("replacement inherited the old table's approval")
	}
	index := baseProposal()
	same := ContentHash(index)
	index.Evidence = p.Evidence
	if ContentHash(index) != same {
		t.Fatal("unrelated action changed with ANALYZE evidence")
	}
}

// Real durable heads deliberately preserve authorizations during metric refresh.
// A changed table invalidates the old decision even when the SQL is identical.
func TestAnalyzeProofReplacementRequiresFreshDecision(t *testing.T) {
	pool, ctx := requireDB(t)
	s := NewStore(pool)
	p := proposal(t, ctx, pool, uniqueDB(t), "ANALYZE public.orders", "")
	p.Evidence = map[string]any{"analyze_relid": uint32(41)}
	first := mustPropose(t, ctx, s, p).Recommendation
	approved, err := s.Approve(ctx, first.ID, first.ContentHash, "user:3")
	if err != nil || approved.State != StateApproved {
		t.Fatalf("original approval = %v, %v", approved.State, err)
	}
	p.Evidence["mod_since_analyze"] = 40001
	refresh := mustPropose(t, ctx, s, p)
	if refresh.Outcome != OutcomeUnchanged || refresh.Recommendation.State != StateApproved {
		t.Fatalf("routine statistics refresh lost approval: %+v", refresh)
	}
	p.Evidence["analyze_relid"] = uint32(42)
	next := mustPropose(t, ctx, s, p)
	r := next.Recommendation
	if next.Outcome != OutcomeRevised || r.ID != first.ID || r.Revision != first.Revision+1 ||
		r.State != StateProposed || r.ApprovedRevision != nil || r.ApprovedHash != "" {
		t.Fatalf("replacement inherited approval, outcome=%s rev=%d state=%s approved=%v",
			next.Outcome, r.Revision, r.State, r.ApprovedRevision)
	}
	_, err = s.Claim(ctx, ClaimRequest{ID: first.ID, Revision: first.Revision, Lease: time.Minute})
	if !errors.Is(err, ErrConflict) || mustGet(t, ctx, s, first.ID).AttemptCount != 0 {
		t.Fatalf("stale claim consumed an attempt, err=%v", err)
	}
}
