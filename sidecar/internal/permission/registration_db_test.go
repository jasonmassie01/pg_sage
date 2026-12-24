package permission_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func permissionDatabase(t *testing.T, name string) *pgxpool.Pool {
	t.Helper()
	db := testdb.PinnedPool(t, testdb.CreateDatabase(t, name))
	if err := schema.Bootstrap(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestPermissionOneVersionHasOneDecision(t *testing.T) {
	db := permissionDatabase(t, "permission_version")
	ctx := t.Context()
	s := permission.NewStore(db, db, "member", "")
	if err := s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	first, err := s.Read(ctx)
	if err != nil || first.Level != permission.Watch || first.Version != 1 {
		t.Fatal(first, err)
	}
	out := make(chan error, 2)
	for _, next := range []permission.Permission{permission.AskMe, permission.ActFor} {
		go func() {
			_, err := s.Save(ctx, next, first.Version, "operator")
			out <- err
		}()
	}
	a, b := <-out, <-out
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), permission.ErrConflict) {
		t.Fatalf("expected one decision and one stale edit, got %v and %v", a, b)
	}
	var audit int
	err = db.QueryRow(ctx, `SELECT count(*) FROM sage.config_audit
  WHERE key='permission' AND changed_by_actor='operator'`).Scan(&audit)
	if err != nil || audit != 1 {
		t.Fatalf("audit=%d err=%v", audit, err)
	}
	r, err := s.Read(ctx)
	if err != nil || r.Version != 2 || r.Level == permission.Watch || s.Display().Level != r.Level {
		t.Fatalf("lost decision: %+v %v", r, err)
	}
	checkFilePrecedence(t, db, s)
}

func checkFilePrecedence(t *testing.T, db *pgxpool.Pool, s *permission.Store) {
	t.Helper()
	ctx := t.Context()
	file := permission.NewStore(db, db, "member", "ask")
	if err := file.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	r, err := file.Read(ctx)
	if err != nil || !r.ReadOnly || r.Level != permission.AskMe || r.Version != 3 {
		t.Fatal(r, err)
	}
	_, err = s.Save(ctx, permission.ActFor, r.Version, "operator")
	if !errors.Is(err, permission.ErrFile) {
		t.Fatalf("stale runtime could override file: %v", err)
	}
	if err = s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	r, err = s.Read(ctx)
	if err != nil || r.ReadOnly || r.Level != permission.Watch || r.Version != 4 {
		t.Fatal(r, err)
	}
}

func TestPermissionUsesTheActualTargetAndIsolatesUndoKinds(t *testing.T) {
	ctx := t.Context()
	meta := permissionDatabase(t, "permission_control")
	db := permissionDatabase(t, "permission_target")
	s := permission.NewStore(meta, db, "orders", "")
	if err := s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Save(ctx, permission.ActFor, 1, "operator"); err != nil || r.Version != 2 {
		t.Fatal(r, err)
	}
	_, err := db.Exec(ctx, `INSERT INTO sage.action_log(action_type,sql_executed,outcome)
 VALUES('create_index','CREATE INDEX i ON t(x)','rolled_back'),
 ('reindex','REINDEX INDEX public.i','rolled_back'),
 ('analyze','ANALYZE public.t','rolled_back'),
 ('vacuum','VACUUM public.t','success')`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Read(ctx)
	if err != nil || !r.RequiresReview(permission.IndexAdd) ||
		r.RequiresReview(permission.Upkeep) || r.RequiresReview(permission.TableSettings) {
		t.Fatalf("unexpected step back: %+v %v", r.Review, err)
	}
	copy := permission.NewStore(meta, meta, "orders", "")
	r, err = copy.Read(ctx)
	if err != nil || r.Level != permission.AskMe || r.Notice == "" || copy.Display().Level != r.Level {
		t.Fatalf("changed database inherited permissions: %+v %v", r, err)
	}
	p, id, err := s.EvidenceTarget(ctx)
	_, other, otherErr := copy.EvidenceTarget(ctx)
	if p != meta || id == "" || id == other || err != nil || otherErr != nil {
		t.Fatalf("evidence binding: same=%v errors=%v,%v", id == other, err, otherErr)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.Read(cancelCtx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
