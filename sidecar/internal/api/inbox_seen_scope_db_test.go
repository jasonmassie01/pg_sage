package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func (f visitFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

type visitGrantFailure struct{}

func (visitGrantFailure) UserDatabaseGrants(context.Context, int) (map[string]string, error) {
	return nil, errors.New("PRIVATE grant lookup on 127.0.0.1")
}

func TestInboxSeenScopeAuthorizationAndErrors(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	body := visitMark(id, visitTime)
	f.exec(t, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
		VALUES($1,'other','viewer')`, f.user.ID)
	for _, input := range []string{"", body} {
		out := f.call(t, visitPath, input, 404)
		missing := f.call(t, "?database=unknown", input, 404)
		if out["error"] != "database not found" || out["error"] != missing["error"] {
			t.Fatalf("disclosed hidden registration %v %v", out, missing)
		}
	}
	f.exec(t, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
		VALUES($1,$2,'viewer')`, f.user.ID, visitDB)
	f.read(t, visitDB, nil)
	failed := f
	failed.h = newTestRouter(f.mgr, f.mgr.Config(), f.pool, nil, nil, nil,
		&RuntimeDeps{DatabaseGrants: visitGrantFailure{}})
	for _, input := range []string{"", body} {
		failed.call(t, visitPath, input, 503)
	}
	f.exec(t, "UPDATE sage.users SET disabled_at=now() WHERE id=$1", f.user.ID)
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, body, 404)
	f.exec(t, "DELETE FROM sage.users WHERE id=$1", f.user.ID)
	f.call(t, visitPath, body, 404)
	f.assertSlots(t, 0)
}

func TestInboxSeenScopeUserIdentityAndRole(t *testing.T) {
	f := visitSetup(t, false)
	base := f.user
	altered := *base
	id := f.read(t, visitDB, nil)
	f.user = &altered
	altered.CreatedAt = altered.CreatedAt.Add(-time.Hour)
	f.call(t, visitPath, visitMark(id, visitTime), 404)
	altered = *base
	altered.Role = auth.RoleAdmin
	f.call(t, visitPath, "", 404)
	f.exec(t, "UPDATE sage.users SET role='admin' WHERE id=$1", base.ID)
	f.exec(t, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
		VALUES($1,'other','viewer')`, base.ID)
	admin := f.read(t, visitDB, nil)
	f.call(t, visitPath, visitMark(admin, visitTime), 200)
	f.assertSlots(t, 1)
	f.exec(t, "DELETE FROM sage.users WHERE id=$1", base.ID)
	f.assertSlots(t, 0)
}

func TestInboxSeenScopeInaccessibleAmbiguousAndReplaced(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	mark := visitMark(id, visitTime)
	f.call(t, visitPath, mark, 200)
	inst := f.mgr.GetInstance(visitDB)
	blockVisit(t, f, mark)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) { s.Connected = false })
	f.call(t, visitPath, mark, 404)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) {
		s.Connected = true
		s.Platform = "neon"
	})
	f.call(t, visitPath, mark, 404)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) { s.Platform = "self-managed" })
	f.exec(t, "DELETE FROM sage.databases WHERE id=$1", inst.DatabaseID)
	f.assertSlots(t, 0)
	f.call(t, visitPath, mark, 404)
	cfg := f.mgr.Config()
	f.mgr = fleet.NewManager(cfg)
	f.register(t, visitDB, f.pool, false)
	f.h = newTestRouter(f.mgr, cfg, f.pool, nil, nil, nil, nil)
	newID := f.read(t, visitDB, nil)
	if id == newID {
		t.Fatal("reused name inherited old identity")
	}
	f.call(t, visitPath, mark, 409)
	f.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "collision",
		DatabaseID: f.mgr.GetInstance(visitDB).DatabaseID})
	f.call(t, visitPath, "", 404)
	f.call(t, visitPath, visitMark(newID, visitTime), 404)
	f.assertSlots(t, 0)
	f.global(t, nil)
}

func blockVisit(t *testing.T, f visitFixture, mark string) {
	t.Helper()
	c := f.mgr.GetInstance(visitDB).ConfigSnapshot()
	for _, statement := range []string{
		"UPDATE sage.databases SET enabled=false",
		"UPDATE sage.databases SET tier='observe_only'",
		"UPDATE sage.databases SET host='PRIVATE.invalid'",
		"UPDATE sage.databases SET port=77",
		"UPDATE sage.databases SET database_name='PRIVATE'",
		"UPDATE sage.databases SET username='PRIVATE'",
		"UPDATE sage.databases SET created_at=NULL",
	} {
		f.exec(t, statement)
		f.call(t, visitPath, "", 404)
		f.call(t, visitPath, mark, 404)
		f.exec(t, `UPDATE sage.databases SET enabled=true,tier='full',host=$1,port=$2,
			database_name=$3,username=$4,created_at=coalesce(created_at,now())`,
			c.Host, c.Port, c.Database, c.User)
	}
}

func TestInboxSeenScopeConcurrentSwap(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	f.call(t, visitPath, visitMark(id, visitTime), 200)
	old := f.mgr.GetInstance(visitDB)
	started, result := make(chan struct{}), make(chan int, 1)
	err := f.mgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
		go func() {
			close(started)
			at := "2026-11-18T12:00:00Z"
			out, _ := visitRequest(f.h, f.user, "POST", visitPath, visitMark(id, at),
				"application/json")
			result <- out.Code
		}()
		<-started
		// Deliberately repeat the timestamp. The runtime itself has changed.
		next := &fleet.DatabaseInstance{Name: visitDB, DatabaseID: old.DatabaseID,
			Pool: old.Pool, Config: old.ConfigSnapshot(), Status: old.SnapshotStatus(),
			RegisteredAt: old.RegisteredAt}
		return op.PublishReplacement(visitDB, old, next)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-result:
		if code != 409 {
			t.Fatalf("stale tab crossed runtime replacement, status %d", code)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("stale tab remained blocked")
	}
	newID := f.read(t, visitDB, visitTime)
	if newID == id {
		t.Fatal("scope did not track the exact runtime generation")
	}
	f.call(t, visitPath, visitMark(newID, visitTime), 200)
	f.assertSlots(t, 1)
	f.global(t, nil)
}

func TestInboxSeenScopeBusyRegistration(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), "UPDATE sage.databases SET enabled=false"); err != nil {
		t.Fatal(err)
	}
	// The old registration is still visible to a normal snapshot here.
	f.call(t, visitPath, visitMark(id, visitTime), 503)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.call(t, visitPath, visitMark(id, visitTime), 404)
	f.assertSlots(t, 0)
	f.global(t, nil)
}

func TestInboxSeenScopeConcurrentTabs(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			at := fmt.Sprintf("2026-11-16T09:%02d:00.123456Z", 11-i)
			w, data := visitRequest(f.h, f.user, http.MethodPost, visitPath, visitMark(id, at),
				"application/json; charset=utf-8")
			got, ok := data["seen_at"].(string)
			if w.Code != 200 || !ok || got < at || data["scope_id"] != id {
				t.Errorf("tab %d marked status %d, seen %q", i, w.Code, got)
			}
		})
	}
	wg.Wait()
	f.read(t, visitDB, "2026-11-16T09:11:00.123456Z")
	f.assertSlots(t, 1)
	f.global(t, nil)
}

func TestInboxSeenScopeDatabaseFailureAndBadQuery(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	f.call(t, "?database=missing", visitMark(id, visitTime), 404)
	for _, q := range []string{"?database=all", "?database=", "?database=.", "?database=..",
		"?database=%2E", "?database=%2E%2E", "?DATABASE=orders",
		"?database=orders&database=other", "?database=a&b=b", "?database=%xx", "?data%zz=foo",
		"?database=" + strings.Repeat("x", 64)} {
		f.call(t, q, visitMark(id, visitTime), 400)
	}
	f.exec(t, "ALTER TABLE sage.inbox_database_seen RENAME TO PRIVATE")
	f.call(t, visitPath, "", 503)
	f.call(t, visitPath, visitMark(id, visitTime), 503)
	f.global(t, nil)
}
