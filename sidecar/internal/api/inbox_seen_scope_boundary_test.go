package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func TestInboxSeenScopeProviderEvidence(t *testing.T) {
	f := visitSetup(t, false)
	original := f.read(t, visitDB, nil)
	old := f.mgr.GetInstance(visitDB)
	cfg := old.ConfigSnapshot()
	status := old.SnapshotStatus()
	status.Platform = "unknown"
	f.call(t, visitPath, visitMark(original, visitTime), 200)
	next := &fleet.DatabaseInstance{Name: visitDB, DatabaseID: old.DatabaseID,
		Config: cfg, Pool: old.Pool, Status: status}
	replaceVisitTarget(t, f, old, next)
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, visitMark(original, visitTime), 404)
	// Supported runtime maps a configured self-managed CNPG cluster to cnpg.
	cfg.CNPG = config.CNPGConfig{Cluster: "orders", Namespace: "growth"}
	status = next.SnapshotStatus()
	status.Platform = "cnpg"
	cluster := &fleet.DatabaseInstance{Name: visitDB, DatabaseID: old.DatabaseID,
		Config: cfg, Pool: old.Pool, Status: status}
	replaceVisitTarget(t, f, next, cluster)
	id := f.read(t, visitDB, nil)
	f.call(t, visitPath, visitMark(original, visitTime), 409)
	f.call(t, visitPath, visitMark(id, visitTime), 200)
	cluster.UpdateStatus(func(s *fleet.InstanceStatus) { s.Capabilities.Provider = "neon" })
	f.call(t, visitPath, "", 404)
	f.assertSlots(t, 1)
	f.global(t, nil)
}

func replaceVisitTarget(t *testing.T, f visitFixture, old, next *fleet.DatabaseInstance) {
	t.Helper()
	err := f.mgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
		return op.PublishReplacement(visitDB, old, next)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInboxSeenScopeClockAndHeaders(t *testing.T) {
	f := visitSetup(t, true)
	id := f.read(t, visitDB, nil)
	for _, stamp := range []string{"0001-01-01T00:00:00.000000001Z",
		"0001-01-01T01:00:00+02:00", "2026-11-31T00:00:00Z"} {
		f.call(t, visitPath, visitMark(id, stamp), 400)
	}
	for _, body := range []string{`{"seen_at":`, `{"seen_at":"ok",`,
		`{"scope_id":"` + id + `", "seen_at":"` + visitTime + `"`} {
		f.call(t, visitPath, body, 400)
	}
	req := httptest.NewRequest("POST", inboxSeenPath+visitPath,
		strings.NewReader(visitMark(id, visitTime)))
	req.Header.Add("Content-Type", "application/json")
	req.Header.Add("Content-Type", "text/plain")
	out := httptest.NewRecorder()
	f.h.ServeHTTP(out, withUser(req, f.user))
	if out.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("ambiguous content type got status %d", out.Code)
	}
	f.assertSlots(t, 0)
	f.global(t, nil)
}

func TestInboxSeenScopePreFilteredRequest(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	for _, method := range []string{"GET", "POST"} {
		r := httptest.NewRequest(method, inboxSeenPath+visitPath,
			strings.NewReader(visitMark(id, visitTime)))
		r.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(r.Context(), visibleDatabasesKey, map[string]bool{"other": true})
		out := httptest.NewRecorder()
		f.h.ServeHTTP(out, withUser(r.WithContext(ctx), f.user))
		if out.Code != 404 || strings.Contains(out.Body.String(), id) {
			t.Fatalf("narrower read filter ignored by %s with status %d", method, out.Code)
		}
	}
	f.assertSlots(t, 0)
	f.global(t, nil)
}
