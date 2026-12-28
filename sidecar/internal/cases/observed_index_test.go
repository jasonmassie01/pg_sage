package cases

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// No concurrency here. The case and identity map belong to this request.
func TestObservedIndexCaseTracksOnlyCurrentTarget(t *testing.T) {
	f := SourceFinding{ID: "7", DatabaseName: "prod", Category: "unused_index",
		ObjectType: "index", ObjectIdentifier: "public.ix",
		RecommendedSQL: "DROP INDEX CONCURRENTLY public.ix",
		RollbackSQL:    "CREATE INDEX ix ON public.orders (a)", ObservedAt: expiryNow,
		Detail: map[string]any{"drop_index_oid": int64(401),
			"table_oid": int64(201), "database_oid": int64(33)}}
	head := headFor(f, recommendation.StateReverted)
	head.ContentHash = recommendation.ContentHash(recommendation.Proposal{
		DatabaseName: "prod", Category: f.Category, Target: f.ObjectIdentifier,
		ForwardSQL: f.RecommendedSQL, InverseSQL: f.RollbackSQL, Evidence: f.Detail,
	})
	for oid, same := range map[int64]bool{401: true, 402: false} {
		f.Detail["drop_index_oid"] = oid
		c := projectFinding(f)
		AttachRecommendation(&c, head, statusURL, expiryNow)
		if c.Recommendation == nil || c.Recommendation.CurrentContent != same ||
			len(c.ActionCandidates) != 1 ||
			(c.ActionCandidates[0].BlockedReason == ReasonRecommendationReverted) != same {
			t.Errorf("index %d: expected current=%v, got %+v", oid, same, c.Recommendation)
		}
	}
}
