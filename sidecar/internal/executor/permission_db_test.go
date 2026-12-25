package executor

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

func TestPermissionStoreConcurrentEditAndRestart(t *testing.T) {
	pool, ctx := requireDB(t)
	name := fmt.Sprintf("permission_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DELETE FROM sage.permission WHERE database_name=$1", name); err != nil {
			t.Error(err)
		}
	})
	s := permission.NewStore(pool, pool, name, "")
	start := permission.Legacy{TrustLevel: "observation", ExecutionMode: "auto"}
	if err := s.Initialize(ctx, start); err != nil {
		t.Fatal(err)
	}
	first, err := s.Read(ctx)
	if err != nil || first.Level != permission.Watch || first.Version != 1 {
		t.Fatalf("default %+v %v", first, err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Save(ctx, permission.AskMe, first.Version, name)
			errs <- err
		}()
	}
	wg.Wait()
	a, b := <-errs, <-errs
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, permission.ErrConflict) || b != nil {
		t.Fatalf("competing writes %v %v", a, b)
	}
	restart := permission.NewStore(pool, pool, name, "")
	if err := restart.Initialize(ctx, start); err != nil {
		t.Fatal(err)
	}
	after, err := restart.Read(ctx)
	if err != nil || after.Level != permission.AskMe || after.Version != 2 || after.UpdatedBy != name {
		t.Fatalf("lost permission after restart %+v %v", after, err)
	}
	var count int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.config_audit
		WHERE key='permission' AND changed_by_actor=$1`, name).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("audit count = %d: %v", count, err)
	}
}

func TestPermissionReadAndCopy(t *testing.T) {
	pool, ctx := requireDB(t)
	name := fmt.Sprintf("copy_%d", time.Now().UnixNano())
	s := permission.NewStore(pool, pool, name, "")
	if _, err := s.Read(ctx); err == nil {
		t.Fatal("missing row became authority")
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DELETE FROM sage.permission WHERE database_name=$1", name); err != nil {
			t.Error(err)
		}
	})
	if err := s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "act", 1, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sage.permission SET identity='another-server'
		WHERE database_name=$1`, name); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read(ctx)
	if err != nil || got.Level != permission.AskMe || got.Notice == "" {
		t.Fatalf("copy became unattended %+v %v", got, err)
	}
	if _, err := s.Save(ctx, "not-a-level", 2, name); !errors.Is(err, permission.ErrInvalid) {
		t.Fatalf("invalid level %v", err)
	}
}

func TestActRequiresReviewAfterTwoUndosUntilSaved(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	s := permission.NewStore(pool, pool, "shop", "")
	if err := s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	row, err := s.Save(ctx, permission.ActFor, 1, "operator")
	if err != nil || row.Level != permission.ActFor {
		t.Fatalf("save: %+v %v", row, err)
	}
	record := func(typ string, age time.Duration) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO sage.action_log(action_type,sql_executed,outcome,measured_at)
 VALUES($1,'fixture','rolled_back',now()-$2::interval)`, typ, age)
		if err != nil {
			t.Fatal(err)
		}
	}
	record("create_index", 31*24*time.Hour)
	record("create_index", 0)
	record("create_statistics", 0)
	row, err = s.Read(ctx)
	if err != nil || row.RequiresReview(permission.IndexAdd) {
		t.Fatalf("counted another kind or old recovery: %+v %v", row, err)
	}
	record("create_index_concurrently", 0)
	row, err = s.Read(ctx)
	if err != nil || !row.RequiresReview(permission.IndexAdd) ||
		row.RequiresReview(permission.TableSettings) || row.RequiresReview("") {
		t.Fatalf("incorrect hold: %+v %v", row, err)
	}
	if _, err = s.Save(ctx, permission.ActFor, row.Version, "operator"); err != nil {
		t.Fatal(err)
	}
	row, err = s.Read(ctx)
	if err != nil || row.RequiresReview(permission.IndexAdd) {
		t.Fatalf("renewed consent ignored: %+v %v", row, err)
	}
}
