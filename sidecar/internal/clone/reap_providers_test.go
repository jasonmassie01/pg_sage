package clone_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/clone"
)

const probeName = "sage-rehearsal-fa01fa01"

// All API calls use the existing in-process HTTP or SDK doubles.
func cleanupReceipt(t *testing.T, p clone.Provider, adapter, scope, ref, state string) (
	clone.Reaper, int64) {
	t.Helper()
	pool := rdsReceiptPool(t)
	var id int64
	err := pool.QueryRow(t.Context(), `INSERT INTO sage.clone_instances
		(deployment_id,adapter,scope,name,ref,purpose,status,expires_at,updated_at)
		VALUES($1,$2,$3,'rehearsal-fa01fa01-0000-4000-8000-000000000001',nullif($4,''),
		'rehearsal',$5,now()-interval '30 minutes',now()-interval '20 minutes')
		RETURNING id`, rdsDeployment, adapter, scope, ref, state).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return clone.Reaper{Store: clone.NewReceiptStore(pool), Provider: p,
		Scope:   clone.ReceiptScope{DeploymentID: rdsDeployment, Adapter: adapter, Scope: scope},
		Purpose: clone.PurposeRehearsal}, id
}

func checkBlocked(t *testing.T, r clone.Reaper, id int64) {
	t.Helper()
	rep, err := r.Reap(t.Context())
	warn := rep.FindFailed[id]
	if err != nil || len(rep.Destroyed) != 0 || warn == nil ||
		strings.Contains(warn.Error(), "private") || strings.Contains(warn.Error(), probeName) {
		t.Fatalf("identity check failed: destroyed=%d warned=%t err=%v",
			len(rep.Destroyed), warn != nil, err)
	}
}

func TestCleanupNeonOldIDWasRenamed(t *testing.T) {
	f := newNeonFake(t)
	const ref = "br-test-231"
	f.branches[ref] = fakeNeonBranch{ID: ref, Name: "sage-rehearsal-f00df00d"}
	f.branches["br-test-321"] = fakeNeonBranch{ID: "br-test-321", Name: probeName}
	p := newNeonProvider(t, f, nil)
	r, id := cleanupReceipt(t, p, clone.NeonAdapter, p.TargetScope(), ref, clone.StatusDestroying)
	checkBlocked(t, r, id)
	if !f.exists(ref) || !f.exists("br-test-321") {
		t.Fatal("a name or ID reused on another branch authorized a delete")
	}
}

func TestCleanupReadyCloudSQLMustStillBeLabelled(t *testing.T) {
	f, base := newCloudSQLFake(t)
	f.put(fakeSQLInstance{Name: probeName, State: "RUNNABLE", Protected: true,
		Labels: map[string]string{"team": "private"}})
	p := newCloudSQLProvider(t, base, nil)
	r, id := cleanupReceipt(t, p, clone.CloudSQLCloneAdapter, "gcp/"+sqlProject,
		probeName, clone.StatusReady)
	checkBlocked(t, r, id)
	if len(f.mutating()) != 0 || !f.exists(probeName) || !f.instance(probeName).Protected {
		t.Fatal("unlabelled replacement was changed or unprotected")
	}
}

func TestCleanupRDSDoesNotTreatMismatchedTagAsAbsence(t *testing.T) {
	f := newRDSFake(t)
	f.put(clone.RDSInstance{ID: probeName, Engine: "postgres", Status: "available",
		Tags: map[string]string{clone.AuroraReceiptTag: "private-other"}})
	p := newRDSProvider(t, f, nil)
	r, id := cleanupReceipt(t, p, clone.RDSRestoreAdapter, "aws/"+rdsRegion, "",
		clone.StatusCreateUncertain)
	checkBlocked(t, r, id)
	if len(f.mutating()) != 0 || !f.exists(probeName) {
		t.Fatal("an untagged resource was touched")
	}
}

func TestCleanupRDSClosedPresentVersusDeleting(t *testing.T) {
	f := newRDSFake(t)
	info := clone.RDSInstance{ID: probeName, Engine: "postgres", Status: "available",
		Tags: map[string]string{clone.AuroraReceiptTag: probeName}}
	f.put(info)
	p := newRDSProvider(t, f, nil)
	r, id := cleanupReceipt(t, p, clone.RDSRestoreAdapter, "aws/"+rdsRegion,
		probeName, clone.StatusDestroyed)
	rep, err := r.Reap(t.Context())
	if err != nil || len(rep.FindFailed) != 1 ||
		!errors.Is(rep.FindFailed[id], clone.ErrCloneLeftBehind) ||
		len(f.mutating()) != 0 {
		t.Fatalf("missed confirmed orphan or changed it: warnings=%d err=%v", len(rep.FindFailed), err)
	}
	info.Status = "deleting"
	f.put(info)
	rep, err = r.Reap(t.Context())
	if err != nil || len(rep.FindFailed) != 0 || len(f.mutating()) != 0 {
		t.Fatalf("misclassified a pending delete: warnings=%d err=%v", len(rep.FindFailed), err)
	}
}

func TestCleanupReservedCloudLabelLostAfterPreflight(t *testing.T) {
	var reads, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		labels := map[string]string{}
		if reads.Add(1) == 1 {
			labels[clone.CloudSQLReceiptLabel] = probeName
		}
		writeSQLJSON(w, map[string]any{"name": probeName, "state": "RUNNABLE",
			"settings": map[string]any{"userLabels": labels}})
	}))
	defer api.Close()
	p := newCloudSQLProvider(t, api.URL, nil)
	r, _ := cleanupReceipt(t, p, clone.CloudSQLCloneAdapter, "gcp/"+sqlProject,
		probeName, clone.StatusDestroying)
	rep, err := r.Reap(t.Context())
	if err != nil || len(rep.Destroyed) != 0 || len(rep.Failed)+len(rep.FindFailed) != 1 ||
		reads.Load() < 2 || writes.Load() != 0 {
		t.Fatalf("label lost: reads=%d writes=%d err=%v", reads.Load(), writes.Load(), err)
	}
}
