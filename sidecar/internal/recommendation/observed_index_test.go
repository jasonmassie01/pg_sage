package recommendation

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func observedDrop() Proposal {
	return Proposal{
		DatabaseName: "prod", Category: "unused_index", ObjectType: "index",
		Target: "public.ix", Severity: "warning", ActionRisk: "safe", Title: "unused",
		ForwardSQL: "DROP INDEX CONCURRENTLY public.ix",
		InverseSQL: "CREATE INDEX ix ON public.orders (a)",
		Evidence: map[string]any{
			"drop_index_oid": int64(4294967295), "table_oid": int64(52), "database_oid": int64(4),
			"unused_since": "2026-11-11T10:03:00Z", "stats_epoch": "2026-10-01T01:00:00Z",
			"usage_evidence": "zero_scans",
		},
	}
}

// Same observation preserves approval through JSON storage and metric refresh.
// An identity field disappearing or changing cannot leave the decision current.
func TestObservedIndexPreconditions(t *testing.T) {
	p := observedDrop()
	base := ContentHash(p)
	for key, value := range p.Evidence {
		if preconditions(p)[key] != value {
			t.Errorf("approval omits %s", key)
		}
		q := p
		q.Evidence = maps.Clone(p.Evidence)
		delete(q.Evidence, key)
		if ContentHash(q) == base {
			t.Errorf("removal of %s retained approval", key)
		}
		q.Evidence[key] = "bad"
		if ContentHash(q) == base {
			t.Errorf("invalid %s retained approval", key)
		}
	}
	p.Evidence["drop_index_oid"] = float64(4294967295)
	p.Evidence["observed_days"] = 20
	p.Evidence["size"] = 42000000
	if ContentHash(p) != base {
		t.Fatalf("JSON round trip or a metric change invalidated the decision")
	}
	p.Category = "duplicate_index"
	p.Evidence = map[string]any{"drop_index_oid": int64(40), "keep_index_oid": int64(30)}
	copies := ContentHash(p)
	p.Evidence["keep_index_oid"] = int64(31)
	if ContentHash(p) == copies {
		t.Fatal("a new retained copy inherited the decision")
	}
}

func putObservedDrop(t *testing.T, pool *pgxpool.Pool, p Proposal) int64 {
	t.Helper()
	ctx := t.Context()
	_, err := pool.Exec(ctx, `UPDATE sage.findings SET status='resolved', resolved_at=now()
		WHERE category=$1 AND object_identifier=$2 AND status='open'`, p.Category, p.Target)
	if err != nil {
		t.Fatal(err)
	}
	id := seedFinding(t, ctx, pool, p.Category, p.Target, p.ForwardSQL, p.InverseSQL)
	raw, err := json.Marshal(p.Evidence)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, "UPDATE sage.findings SET detail=$2 WHERE id=$1", id, raw)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestObservedIndexNewDecision(t *testing.T) {
	pool, ctx := isolatedPool(t)
	s := NewStore(pool)
	p := observedDrop()
	firstID := putObservedDrop(t, pool, p)
	a := mustPropose(t, ctx, s, p).Recommendation
	if _, err := s.Approve(ctx, a.ID, a.ContentHash, "user:4"); err != nil {
		t.Fatal(err)
	}
	p.Evidence["observed_days"] = 30
	idle := mustPropose(t, ctx, s, p)
	if idle.Outcome != OutcomeUnchanged || idle.Recommendation.State != StateApproved {
		t.Fatalf("unchanged refresh discarded the current approval: %+v", idle)
	}
	// A later episode can have byte-identical evidence after a held or cleared cycle.
	secondID := putObservedDrop(t, pool, p)
	b := mustPropose(t, ctx, s, p).Recommendation
	if b.State != StateProposed || b.ApprovedHash != "" || b.FindingID == nil ||
		*b.FindingID != secondID || b.ID == a.ID && b.ContentHash == a.ContentHash {
		t.Fatalf("finding %d inherited the decision on %d: %+v", secondID, firstID, b)
	}
	_, err := s.Claim(ctx, ClaimRequest{ID: a.ID, Revision: a.Revision, Lease: time.Minute})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("superseded decision could still claim: %v", err)
	}
	if _, err := s.Approve(ctx, b.ID, b.ContentHash, "user:4"); err != nil {
		t.Fatal(err)
	}
	claim, err := s.Claim(ctx, ClaimRequest{ID: b.ID, Revision: b.Revision, Lease: time.Minute})
	if err != nil || claim.ID != b.ID || claim.Attempt != 1 || claim.ContentHash != b.ContentHash {
		t.Fatalf("fresh approval was not claimable: %+v %v", claim, err)
	}
}

func TestObservedIndexHeldAndStale(t *testing.T) {
	pool, ctx := isolatedPool(t)
	s := NewStore(pool)
	p := observedDrop()
	prior := putObservedDrop(t, pool, p)
	a := mustPropose(t, ctx, s, p).Recommendation
	setState(t, ctx, pool, a.ID, StateApplying)
	q := observedDrop()
	q.Evidence["drop_index_oid"] = int64(400)
	current := putObservedDrop(t, pool, q)
	held := mustPropose(t, ctx, s, q)
	head := mustGet(t, ctx, s, a.ID)
	if held.Outcome != OutcomeHeld || head.FindingID == nil || *head.FindingID != prior ||
		head.ContentHash != a.ContentHash || head.State != StateApplying {
		t.Errorf("in-flight operation rebound to %d: %+v", current, head)
	}
	setState(t, ctx, pool, a.ID, StateVerified)
	stale := mustPropose(t, ctx, s, p)
	if stale.Outcome != OutcomeNoFinding || stale.Recommendation.ID != 0 {
		t.Errorf("stale evidence adopted the open finding: %+v", stale)
	}
	fresh := mustPropose(t, ctx, s, q).Recommendation
	if fresh.FindingID == nil || *fresh.FindingID != current || fresh.State != StateProposed ||
		fresh.ContentHash == a.ContentHash {
		t.Errorf("fresh recommendation failed to bind the new object: %+v", fresh)
	}
}

func TestObservedIndexLegacyQueue(t *testing.T) {
	pool, ctx := isolatedPool(t)
	p := observedDrop()
	id := putObservedDrop(t, pool, p)
	actor := 7
	pending := queueRow(t, ctx, pool, id, p.ForwardSQL, p.InverseSQL, "pending", nil)
	approved := queueRow(t, ctx, pool, id, p.ForwardSQL, p.InverseSQL, "approved", &actor)
	other := queueRow(t, ctx, pool, id, p.ForwardSQL, p.InverseSQL, "pending", nil)
	_, err := pool.Exec(ctx, `UPDATE sage.action_queue SET identity_key='plan_step:fixture',
		action_type='replace_index' WHERE id=$1`, other)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		report, err := MigrateLegacy(ctx, pool, p.DatabaseName)
		if err != nil || report.ApprovalsMigrated != 0 {
			t.Fatalf("old unbound approval migrated: %+v %v", report, err)
		}
		for key, want := range map[int]string{
			pending: "superseded", approved: "superseded", other: "pending",
		} {
			var status string
			err := pool.QueryRow(ctx, `SELECT status FROM sage.action_queue
				WHERE id=$1 AND recommendation_id IS NULL`, key).Scan(&status)
			if err != nil || status != want {
				t.Errorf("queue %d status=%q want %s err=%v", key, status, want, err)
			}
		}
	}
}
