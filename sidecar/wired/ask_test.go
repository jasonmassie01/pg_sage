//go:build wired

package wired

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

type approval struct {
	ID       int    `json:"queue_id"`
	Hash     string `json:"card_hash"`
	SQL      string
	Database string
}

type shop struct {
	*sage
	pool *pgxpool.Pool
	name string
}

const seed = `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
 CREATE TABLE orders(id int PRIMARY KEY);
 INSERT INTO orders SELECT generate_series(1,200000);
 CREATE TABLE order_items(id int PRIMARY KEY, order_id int NOT NULL REFERENCES orders);
 INSERT INTO order_items SELECT g,1+g%200000 FROM generate_series(1,300000) g;
 ANALYZE orders; ANALYZE order_items`

func openShop(t *testing.T) *shop {
	t.Helper()
	dsn := testdb.CreateDatabase(t, "wired")
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(t.Context(), seed); err != nil {
		t.Fatal(err)
	}
	s := &shop{startSage(t, dsn), pool, pool.Config().ConnConfig.Database}
	if n := s.indexes(false); n != 0 {
		t.Fatalf("new shop already has %d indexes", n)
	}
	return s
}

func (s *shop) permission(level string) {
	s.t.Helper()
	route := "/api/v1/databases/" + s.name + "/permission"
	var current struct {
		Key     string `json:"registration_key"`
		Version int64
		Level   string
	}
	if code := s.call("GET", route, nil, &current); code != 200 || current.Key == "" || current.Version < 1 {
		s.t.Fatalf("read permission: %d", code)
	}
	body := map[string]any{"level": level, "version": current.Version, "registration_key": current.Key}
	if code := s.call("PUT", route, body, nil); code != 200 {
		s.t.Fatalf("set %s: %d", level, code)
	}
	if code := s.call("GET", route, nil, &current); code != 200 || current.Level != level {
		s.t.Fatalf("saved %q, read %q: %d", level, current.Level, code)
	}
}

func (s *shop) indexes(valid bool) int {
	s.t.Helper()
	var count int
	err := s.pool.QueryRow(s.t.Context(), `SELECT count(*) FROM pg_index
 WHERE indrelid='public.order_items'::regclass AND indkey[0]=2
 AND (NOT $1 OR indisvalid)`, valid).Scan(&count)
	if err != nil {
		s.t.Fatal(err)
	}
	return count
}

func (s *shop) card() (approval, bool) {
	var page struct{ Cards []approval }
	if code := s.call("GET", "/api/v1/approvals?database="+s.name, nil, &page); code != 200 {
		s.t.Fatalf("list approvals: %d", code)
	}
	for _, c := range page.Cards {
		if c.Database == s.name && strings.Contains(c.SQL, "order_items") &&
			strings.Contains(c.SQL, "order_id") && c.ID > 0 && c.Hash != "" {
			return c, true
		}
	}
	return approval{}, false
}

func (s *shop) ask() approval {
	s.t.Helper()
	s.permission("watch")
	s.permission("ask")
	var c approval
	s.until("a question about order_items", 2*time.Minute, func() bool {
		var ok bool
		c, ok = s.card()
		return ok
	})
	if s.indexes(false) != 0 {
		s.t.Fatal("executed before approval")
	}
	return c
}

func (s *shop) approve(c approval) int {
	path := fmt.Sprintf("/api/v1/approvals/%d/approve?database=%s", c.ID, s.name)
	return s.call("POST", path, map[string]string{"card_hash": c.Hash}, nil)
}

func (s *shop) build(c approval) {
	s.t.Helper()
	if code := s.approve(c); code != 200 && code != 202 {
		s.t.Fatalf("approve: %d", code)
	}
	s.until("one valid build", 2*time.Minute, func() bool { return s.indexes(true) == 1 })
	if s.indexes(false) != 1 {
		s.t.Fatal("another index was left behind")
	}
}

func TestWired_CHG07_AskMeansAsk(t *testing.T) {
	s := openShop(t)
	c := s.ask()
	stale := c
	stale.Hash = strings.Repeat("0", 64)
	if code := s.approve(stale); code != 409 || s.indexes(false) != 0 {
		t.Fatalf("stale review was not refused: %d", code)
	}
	s.build(c)
}

func TestWired_CHG07_WatchNewIssue(t *testing.T) {
	s := openShop(t)
	s.permission("watch")
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `CREATE TABLE other_orders(id int PRIMARY KEY,order_id int REFERENCES orders);
 INSERT INTO other_orders SELECT g,g FROM generate_series(1,200000) g;
 ANALYZE other_orders`)
	if err != nil {
		t.Fatal(err)
	}
	route := "/api/v1/databases/" + s.name + "/checkup/run"
	if code := s.call("POST", route, map[string]string{}, nil); code != 200 {
		t.Fatal(code)
	}
	s.until("watch-only issue", 2*time.Minute, func() bool {
		var open bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.findings
 WHERE category='missing_fk_index' AND recommended_sql LIKE '%other_orders%')`).Scan(&open)
		if err != nil {
			t.Fatal(err)
		}
		return open
	})
	var count int
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM sage.action_queue
 WHERE proposed_sql LIKE '%other_orders%' AND status='pending'`).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("watch queued %d changes: %v", count, err)
	}
}
