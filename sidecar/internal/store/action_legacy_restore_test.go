package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The HTTP chain races two approvals. Here each case isolates one exact
// transformation accepted at admission, including predicates and literals.
func TestReviewLegacyRestoreBinding(t *testing.T) {
	const original = `CREATE UNIQUE INDEX "Case Id" ON public.orders USING btree (id) ` +
		`WHERE (note = 'Paid  NOW CONCURRENTLY'::text);`
	const expected = `CREATE UNIQUE INDEX CONCURRENTLY "Case Id" ON public.orders USING btree (id) ` +
		`WHERE (note = 'Paid  NOW CONCURRENTLY'::text)`
	ctx := t.Context()
	p := testdb.PinnedPool(t, testdb.CreateDatabase(t, "legacy_restore"))
	if err := schema.Bootstrap(ctx, p); err != nil {
		t.Fatal(err)
	}
	s := NewActionStore(p)
	for _, tc := range []struct{ name, replace, with string }{
		{"literal", "Paid", "paid"},
		{"spacing", "Paid  NOW", "Paid NOW"},
		{"keyword", "NOW CONCURRENTLY", "NOW"},
		{"target", "Case Id", "Case Other"},
		{"unique", "UNIQUE ", ""},
		{"missing", expected, ""},
		{"exact", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proposed := strings.Replace(expected, tc.replace, tc.with, 1)
			finding, action := legacyDrop(t, s, original)
			id, err := s.ProposeWithMetadata(ctx, nil, finding, proposed, "", "safe",
				ActionProposalMetadata{ActionType: "restore_dropped_index",
					IdentityKey:    fmt.Sprintf("restore_dropped_index:action:%d", action),
					PolicyDecision: "queue_approval"})
			if err != nil || id <= 0 {
				t.Fatalf("queue legacy restore %d: %v", id, err)
			}
			checkLegacyAdmission(t, s, finding, id, proposed, tc.name == "exact")
		})
	}
}

func legacyDrop(t *testing.T, s *ActionStore, original string) (int, int64) {
	t.Helper()
	var finding int
	var action int64
	err := s.pool.QueryRow(t.Context(), `WITH f AS (
 INSERT INTO sage.findings(category,severity,object_type,object_identifier,title,detail,
 status,resolved_at) VALUES ('unused_index','warning','index','public.Case Id','Dropped index',
 '{}','resolved',now()) RETURNING id)
 INSERT INTO sage.action_log(action_type,finding_id,sql_executed,rollback_sql,outcome)
 SELECT 'drop_index',id,'DROP INDEX CONCURRENTLY public."Case Id"',$1,'rollback_withheld'
 FROM f RETURNING finding_id,id`, original).Scan(&finding, &action)
	if err != nil || finding <= 0 || action <= 0 {
		t.Fatalf("legacy drop %d/%d: %v", finding, action, err)
	}
	return finding, action
}

func checkLegacyAdmission(t *testing.T, s *ActionStore, finding, id int, sql string, valid bool) {
	t.Helper()
	ctx := t.Context()
	rows, err := s.ListPendingByFinding(ctx, finding)
	if err != nil {
		t.Fatal(err)
	}
	if valid {
		if len(rows) != 1 || rows[0].ID != id || rows[0].ProposedSQL != sql {
			t.Fatalf("wrong restore: %+v", rows)
		}
		a, err := s.ApproveExpecting(ctx, id, 1, sql)
		if err != nil || a == nil || a.Status != "approved" || a.ID != id || a.ProposedSQL != sql {
			t.Fatalf("legacy approval: %+v %v", a, err)
		}
		return
	}
	if len(rows) != 0 {
		t.Fatalf("published a changed restore: %+v", rows)
	}
	a, err := s.Schedule(ctx, id, 1, sql, time.Now().Add(time.Hour), nil)
	if !errors.Is(err, ErrNotSchedulable) || a != nil {
		t.Fatalf("scheduled changed restore: %+v %v", a, err)
	}
	if a, err = s.Approve(ctx, id, 1); !errors.Is(err, pgx.ErrNoRows) || a != nil {
		t.Fatalf("approved changed restore: %+v %v", a, err)
	}
}
