package api

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/fleet"
)

func TestInboxSeenScopeRetargetSameID(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	f.call(t, visitPath, visitMark(id, visitTime), 200)
	other := planDB(t, "retarget_visit")
	acquired := other.Stat().AcquireCount()
	old := f.mgr.GetInstance(visitDB)
	cfg := old.ConfigSnapshot()
	c := other.Config().ConnConfig
	cfg.Host, cfg.Port, cfg.Database, cfg.User = c.Host, int(c.Port), c.Database, c.User
	f.exec(t, `UPDATE sage.databases SET host=$1,port=$2,database_name=$3,username=$4
		WHERE id=$5`, cfg.Host, cfg.Port, cfg.Database, cfg.User, old.DatabaseID)
	// Metadata has changed but the old runtime has not yet been replaced.
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, visitMark(id, visitTime), 404)
	err := f.mgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
		next := &fleet.DatabaseInstance{Name: visitDB, DatabaseID: old.DatabaseID,
			Pool: other, Config: cfg, Status: old.SnapshotStatus(),
			RegisteredAt: old.RegisteredAt}
		return op.PublishReplacement(visitDB, old, next)
	})
	if err != nil {
		t.Fatal(err)
	}
	next := f.read(t, visitDB, nil)
	if next == id {
		t.Fatal("a new target reused a previous scope")
	}
	f.call(t, visitPath, visitMark(id, visitTime), 409)
	const earlier = "2026-11-16T08:50:00Z"
	f.call(t, visitPath, visitMark(next, earlier), 200)
	f.read(t, visitDB, earlier)
	f.global(t, nil)
	f.assertSlots(t, 1)
	if acquired != other.Stat().AcquireCount() {
		t.Fatal("scoped bookmark queried a member")
	}
}

type visitStaleGrants struct{}

func (visitStaleGrants) UserDatabaseGrants(context.Context, int) (map[string]string, error) {
	return nil, nil
}

// A successful initial grant read can become stale before the transaction.
func TestInboxSeenScopeRecheckVisibilityAndRevision(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	body := visitMark(id, visitTime)
	f.h = newTestRouter(f.mgr, f.mgr.Config(), f.pool, nil, nil, nil,
		&RuntimeDeps{DatabaseGrants: visitStaleGrants{}})
	f.exec(t, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
		VALUES($1,'other','viewer')`, f.user.ID)
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, body, 404)
	f.exec(t, "DELETE FROM sage.user_database_grants WHERE user_id=$1", f.user.ID)
	f.exec(t, "UPDATE sage.databases SET enabled=false")
	f.exec(t, "UPDATE sage.databases SET enabled=true")
	f.call(t, visitPath, body, 409)
	if next := f.read(t, visitDB, nil); next == id {
		t.Fatal("disabled and re-enabled registration accepted a previous scope")
	}
	f.assertSlots(t, 0)
	f.global(t, nil)
}

func TestInboxSeenScopeStandaloneAmbiguity(t *testing.T) {
	f := visitSetup(t, true)
	id := f.read(t, visitDB, nil)
	base := f.mgr.Config()
	base.Mode = "fleet"
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, visitMark(id, visitTime), 404)
	base.Mode = "standalone"
	f.register(t, "second", f.pool, true)
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, visitMark(id, visitTime), 404)
	f.assertSlots(t, 0)
	f.global(t, nil)
}
