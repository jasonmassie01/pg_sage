//go:build wired

package wired

import (
	"strings"
	"testing"
	"time"
)

func TestWired_CHG09_UndoRemovesOnlyReviewedIndex(t *testing.T) {
	s := openShop(t)
	s.build(s.ask())
	type entry struct {
		ID       string
		Review   string `json:"rollback_review"`
		SQL      string `json:"sql_executed"`
		Database string `json:"database_name"`
	}
	var run entry
	s.until("reviewable undo", time.Minute, func() bool {
		var page struct{ Actions []entry }
		if code := s.call("GET", "/api/v1/actions?database="+s.name, nil, &page); code != 200 {
			t.Fatal(code)
		}
		for _, a := range page.Actions {
			if a.Database == s.name && strings.Contains(a.SQL, "order_items") && a.Review != "" {
				run = a
				return true
			}
		}
		return false
	})
	path := "/api/v1/actions/" + run.ID + "/rollback?database=" + s.name
	in := map[string]string{"record_kind": "executed", "reason": "Verify recovery of shop"}
	code := s.call("POST", path, in, nil, strings.Repeat("0", 64))
	if (code != 409 && code != 412) || s.indexes(true) != 1 {
		t.Fatalf("stale undo: %d", code)
	}
	if code = s.call("POST", path, in, nil, run.Review); code/100 != 2 {
		t.Fatal(code)
	}
	s.until("no index on order_id after undo", time.Minute, func() bool { return s.indexes(false) == 0 })
	var ok bool
	err := s.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_index
 WHERE indrelid='order_items'::regclass AND indisprimary AND indisvalid)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("primary key lost", err)
	}
}
