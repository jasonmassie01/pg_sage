//go:build cgo

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These real, disposable audit histories deliberately use IDs above the exact
// JavaScript integer range. The fixture's own role needs no managed agent login.
const auditHigh int64 = 1 << 53

func auditWindow(t *testing.T) (Target, ActivityRequest) {
	t.Helper()
	target := Target{Name: "db", DatabaseID: "00000000-0000-4000-8000-00000000a165",
		Pool: livePool(t)}
	ensurePSS(t, target.Pool)
	from := time.Now().UTC().Truncate(time.Second).Add(-time.Second)
	req := ActivityRequest{PrincipalID: randomPrincipalID(t), From: from,
		To: from.Add(time.Second), Limit: 2}
	t.Cleanup(func() {
		if _, err := target.Pool.Exec(context.Background(),
			"DELETE FROM sage.guard_query_audit WHERE principal_id=$1", req.PrincipalID); err != nil {
			t.Errorf("cleaning up synthetic history: %v", err)
		}
	})
	return target, req
}

func insertAuditAt(t *testing.T, target Target, req ActivityRequest, id, micros int64) {
	t.Helper()
	at := req.From.Add(time.Duration(micros) * time.Microsecond)
	_, err := target.Pool.Exec(context.Background(), `
		INSERT INTO sage.guard_query_audit
			(id, principal_id, database_id, at, verdict, reason, envelope_hash, classes)
		VALUES ($1, $2, $3::uuid, $4, 'blocked', 'policy', 'synthetic', '{internal}')`,
		id, req.PrincipalID, target.DatabaseID, at)
	if err != nil {
		t.Fatalf("seeding synthetic audit: %v", err)
	}
}

func activityPage(t *testing.T, target Target, req ActivityRequest) Activity {
	t.Helper()
	page, err := ReadActivity(context.Background(), target, req)
	if err != nil {
		t.Fatalf("read activity: %v", err)
	}
	if page.Database != target.Name || page.Queries == nil || len(page.Queries) > req.Limit {
		t.Fatalf("database %q returned %d audit records for limit %d",
			page.Database, len(page.Queries), req.Limit)
	}
	return page
}

func checkHistory(t *testing.T, target Target, req ActivityRequest, want []int64) {
	t.Helper()
	for len(want) > 0 {
		page := activityPage(t, target, req)
		count := min(req.Limit, len(want))
		if len(page.Queries) != count {
			t.Fatalf("cursor %q got %d records, want %d", req.Cursor, len(page.Queries), count)
		}
		for i, got := range page.Queries {
			if got.ID != want[i] || got.Verdict != VerdictBlocked || got.Reason != "policy" {
				t.Fatalf("cursor %q entry %d got %d, want %d blocked by policy",
					req.Cursor, i, got.ID, want[i])
			}
		}
		cursor := ""
		if count < len(want) {
			cursor = strconv.FormatInt(want[count-1], 10)
		}
		if page.NextCursor != cursor {
			t.Fatalf("got next cursor %q, want %q", page.NextCursor, cursor)
		}
		req.Cursor = cursor
		want = want[count:]
	}
}

func TestActivityCursorChronologicalTraversal(t *testing.T) {
	target, req := auditWindow(t)
	// Out-of-order inserts, adjacent microseconds, a tie spanning a page
	// boundary, inclusive From, and exclusions on both sides of the window.
	for offset, at := range []int64{8, 7, 5, 5, 9, 0, -1, 1_000_000} {
		insertAuditAt(t, target, req, auditHigh+int64(offset+1), at)
	}
	want := []int64{auditHigh + 5, auditHigh + 1, auditHigh + 2,
		auditHigh + 4, auditHigh + 3, auditHigh + 6}
	for _, size := range []int{1, 2, 3, 6, MaxActivityLimit} {
		t.Run(fmt.Sprintf("size_%d", size), func(t *testing.T) {
			t.Parallel() // concurrent readers of the same principal and audit history
			page := req
			page.Limit = size
			checkHistory(t, target, page, want)
		})
	}
}

func TestActivityCursorExactWireID(t *testing.T) {
	target, req := auditWindow(t)
	const id = int64(9223372036854775807)
	insertAuditAt(t, target, req, id, 999_999)
	insertAuditAt(t, target, req, auditHigh+11, 30)
	req.Limit = 1
	page := activityPage(t, target, req)
	data, err := json.Marshal(page.Queries)
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID     int64  `json:"id"`
		IDText string `json:"id_text"`
	}
	if err = json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != id || entries[0].IDText != "9223372036854775807" ||
		page.NextCursor != entries[0].IDText {
		t.Fatalf("exact ID lost: entries %+v, next cursor %q", entries, page.NextCursor)
	}
	req.Cursor = page.NextCursor
	checkHistory(t, target, req, []int64{auditHigh + 11})
}

func TestActivityCursorDatabaseIdentity(t *testing.T) {
	target, req := auditWindow(t)
	check := func(target Target) {
		t.Helper()
		raw, err := json.Marshal(activityPage(t, target, req))
		if err != nil {
			t.Fatal(err)
		}
		var identity struct {
			Name string `json:"database"`
			ID   string `json:"database_id"`
		}
		if err := json.Unmarshal(raw, &identity); err != nil {
			t.Fatal(err)
		}
		if identity.Name != target.Name || identity.ID != target.DatabaseID {
			t.Errorf("activity identity = %+v, want %s/%s", identity, target.Name, target.DatabaseID)
		}
	}
	check(target)
	target.DatabaseID = "00000000-0000-4000-8000-00000000a167"
	check(target)
}

func TestActivityCursorRejectsNonCanonicalIDs(t *testing.T) {
	for _, bad := range []string{"0", "-1", "+1", "001", " 42", "4.2", "1e5",
		"9223372036854775808", "1 OR true", strings.Repeat("0", 1024) + "1"} {
		req := ActivityRequest{PrincipalID: "agp_x", Limit: 1, Cursor: bad}
		assertInvalidAnchor(t, Target{}, req)
	}
}

func assertInvalidAnchor(t *testing.T, target Target, req ActivityRequest) string {
	t.Helper()
	got, err := ReadActivity(context.Background(), target, req)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cursor") {
		t.Fatalf("expected invalid cursor, got %v", err)
	}
	if !reflect.DeepEqual(got, Activity{}) {
		t.Fatal("invalid cursor leaked partial activity")
	}
	return err.Error()
}

func TestActivityCursorChecksScopeAndExpiry(t *testing.T) {
	target, req := auditWindow(t)
	const anchor = auditHigh + 20
	insertAuditAt(t, target, req, anchor, 90)
	insertAuditAt(t, target, req, anchor-1, 89)
	req.Cursor = strconv.FormatInt(anchor, 10)
	otherDB := target
	otherDB.DatabaseID = "00000000-0000-4000-8000-00000000a166"
	insertAuditAt(t, otherDB, req, anchor-2, 80)
	checkHistory(t, target, req, []int64{anchor - 1})
	probe := req
	probe.Cursor = "invalid"
	common := assertInvalidAnchor(t, target, probe)
	check := func(t *testing.T, db Target, request ActivityRequest) {
		t.Helper()
		if got := assertInvalidAnchor(t, db, request); got != common {
			t.Fatal("cursor response disclosed whether a foreign record exists")
		}
	}
	t.Run("other database", func(t *testing.T) { check(t, otherDB, req) })
	t.Run("other principal", func(t *testing.T) {
		foreign := req
		foreign.PrincipalID = randomPrincipalID(t)
		check(t, target, foreign)
	})
	t.Run("after expiry", func(t *testing.T) {
		outside := req
		outside.From = req.From.Add(91 * time.Microsecond)
		check(t, target, outside)
	})
	t.Run("exclusive end", func(t *testing.T) {
		outside := req
		outside.To = req.From.Add(90 * time.Microsecond)
		check(t, target, outside)
	})
	t.Run("missing", func(t *testing.T) {
		missing := req
		missing.Cursor = strconv.FormatInt(anchor+1, 10)
		check(t, target, missing)
	})
}

func TestActivityCursorNewEventsAndRetention(t *testing.T) {
	target, req := auditWindow(t)
	const anchor = auditHigh + 31
	insertAuditAt(t, target, req, anchor-1, 43)
	insertAuditAt(t, target, req, anchor, 42)
	insertAuditAt(t, target, req, anchor+1, 42)
	// Same-time larger ID orders ahead of the anchor.
	first := activityPage(t, target, req)
	if len(first.Queries) != 2 || first.Queries[0].ID != anchor-1 ||
		first.NextCursor != strconv.FormatInt(anchor+1, 10) {
		t.Fatalf("bad first page, cursor %q", first.NextCursor)
	}
	req.Cursor = first.NextCursor
	insertAuditAt(t, target, req, anchor+2, 44)
	insertAuditAt(t, target, req, anchor+3, 41)
	checkHistory(t, target, req, []int64{anchor, anchor + 3})
	_, err := target.Pool.Exec(context.Background(),
		"DELETE FROM sage.guard_query_audit WHERE principal_id=$1 AND id=$2",
		req.PrincipalID, anchor+1)
	if err != nil {
		t.Fatal(err)
	}
	assertInvalidAnchor(t, target, req)
}

func TestActivityCursorEmptyAndLimit(t *testing.T) {
	target, req := auditWindow(t)
	req.Limit = MaxActivityLimit
	if p := activityPage(t, target, req); len(p.Queries) != 0 || p.NextCursor != "" {
		t.Fatal("empty history returned records or a cursor")
	}
	const base = auditHigh + 100
	_, err := target.Pool.Exec(context.Background(), `
		INSERT INTO sage.guard_query_audit
			(id, principal_id, database_id, at, verdict, reason, envelope_hash)
		SELECT $1::bigint + i, $2, $3::uuid, $4, 'blocked', 'policy', 'synthetic'
		FROM generate_series(1,$5::int) AS i`,
		base, req.PrincipalID, target.DatabaseID, req.From, MaxActivityLimit+1)
	if err != nil {
		t.Fatalf("seeding page boundary: %v", err)
	}
	want := make([]int64, MaxActivityLimit+1)
	for i := range want {
		want[i] = base + int64(len(want)-i)
	}
	checkHistory(t, target, req, want)
	req.Cursor = strconv.FormatInt(want[len(want)-1], 10)
	last := activityPage(t, target, req)
	if len(last.Queries) != 0 || last.NextCursor != "" {
		t.Fatal("valid last anchor returned a spurious result")
	}
}

func TestActivityCursorReadFailureIsUnavailable(t *testing.T) {
	target, req := auditWindow(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rows, next, err := readAudit(ctx, target, req, 1001)
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrInvalid) || rows != nil || next != "" {
		t.Fatalf("cancelled read: %d rows, cursor %q, error %v", len(rows), next, err)
	}
}
