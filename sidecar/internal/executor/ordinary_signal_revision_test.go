package executor

import (
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

func syntheticApproval(t *testing.T, pid int) ordinaryApproval {
	t.Helper()
	pool, _ := requireDB(t)
	s := time.Now().UTC().Add(-time.Hour)
	return newOrdinaryApproval(t, pool, sleepingBackend{pid: pid, backendStart: s,
		queryStart: s.Add(time.Minute), query: "SELECT 1", queryID: 9007199254740993})
}

// Publish a completely valid replacement observation without yet touching
// the older recommendation. This is the interval between the two writes.
func (o ordinaryApproval) replaceObservation(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var data []byte
	err := o.e.pool.QueryRow(ctx, `SELECT jsonb_set(detail,'{query_start}',to_jsonb(
		(detail->>'query_start')::timestamptz + interval '1 second')) FROM sage.findings WHERE id=$1`,
		*o.c.FindingID).Scan(&data)
	if err != nil {
		t.Fatal(err)
	}
	gen := backendguard.SignalGeneration(o.e.databaseName, o.f.Category, o.f.RecommendedSQL, data)
	if gen == "" || gen == o.c.Current.Preconditions["signal_generation"] {
		t.Fatal("fixture did not produce a new generation")
	}
	_, err = o.e.pool.Exec(ctx, `UPDATE sage.findings SET detail=jsonb_set(
		$2::jsonb,'{signal_generation}',to_jsonb($3::text)) WHERE id=$1`, *o.c.FindingID, data, gen)
	if err != nil {
		t.Fatal(err)
	}
}

func TestOrdinarySignalApprovedRevisionComparedWithFreshFinding(t *testing.T) {
	o := syntheticApproval(t, 2147483316)
	q := o.approve(t)
	o.replaceObservation(t)
	run, err := o.e.RunApprovedAction(t.Context(), q, 7)
	if !errors.Is(err, ErrBackendEvidenceStale) || run.ActionLogID != 0 {
		t.Fatalf("fresh evidence reused old authority %+v err=%v", run, err)
	}
	o.untouched(t)
}

func TestOrdinarySignalOperatorRetryKeepsOriginalReview(t *testing.T) {
	o := syntheticApproval(t, 2147483317)
	approved, err := o.e.recs.Approve(t.Context(), o.c.ID, o.c.ContentHash, "user:7")
	if err != nil {
		t.Fatal(err)
	}
	o.c.Recommendation = approved
	o.replaceObservation(t)
	o.e.reconcileOperatorApproval(t.Context(), o.c, 7)
	o.expectSignalState(t, "superseded")
}

func TestOrdinarySignalProposalRequiresPinnedOrigin(t *testing.T) {
	o := syntheticApproval(t, 2147483318)
	ctx := t.Context()
	fid := int(*o.c.FindingID)
	id, err := o.e.proposeForApproval(ctx, fid, o.f, nil)
	if id != 0 || !errors.Is(err, ErrBackendEvidenceStale) {
		t.Fatalf("unbound finding proposal %d err=%v", id, err)
	}
	delete(o.c.Current.Preconditions, "signal_generation")
	id, err = o.e.proposeForApproval(ctx, fid, o.f, &o.c)
	if id != 0 || !errors.Is(err, ErrBackendEvidenceStale) {
		t.Fatalf("unbound revision proposal %d err=%v", id, err)
	}
	if pending, err := o.q.HasPendingForFinding(ctx, fid); err != nil || pending {
		t.Fatalf("legacy confirmation requested, err=%v", err)
	}
}
