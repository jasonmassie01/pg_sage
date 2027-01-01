package upgradecheck

import (
	"context"
	"strings"
	"testing"
)

// A static snapshot reader isolates mixed reports from the protocol tests.
// Real catalog results with an exact window count are exercised below.
func TestSourceCopyKindEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		c          Check
		bad, block bool
	}{
		{Check{Status: Pass}, false, false},
		{Check{Status: Pass, Totals: map[string]int{"cast": 1}}, true, false},
		{Check{Status: Pass, Totals: map[string]int{"cast": -1}}, true, false},
		{Check{Status: Block, Total: 2, Totals: map[string]int{"cast": 1}}, true, true},
		{Check{Status: Block, Total: 1, Totals: map[string]int{"cast": 1}}, false, true},
		{Check{Status: Block, Total: 1, Totals: map[string]int{"btree_gist": 1}}, true, true},
	} {
		o, s := copyFixture()
		tc.c.ID = "casts"
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			x := s
			if !q.Inventory {
				x.DB = q.DB
				if q.DB.OID == 5 {
					x.Checks = append([]Check(nil), s.Checks...)
					x.Checks[2] = tc.c
				}
			}
			return x, nil
		})
		bad := strings.Contains(r.Databases[1].Gap, "casts")
		if bad != tc.bad || r.Complete == bad || (r.Status == Block) != tc.block ||
			(r.Status == Pass) != (!tc.bad && !tc.block) {
			t.Errorf("unexpected interpretation for %+v: %+v", tc, r)
		}
	}
}

func TestSourceCopyMemberProgress(t *testing.T) {
	t.Parallel()
	_, s := copyFixture()
	broken := append([]Check(nil), s.Checks...)
	broken[0].Incomplete = true
	broken[2].Status = Block
	broken[2].Total = 1
	broken[3].SQLState = "57014"
	for _, tc := range []struct {
		checks []Check
		want   int
	}{
		{nil, 0}, {s.Checks[:0], 0}, {s.Checks, 4}, {s.Checks[:3], 3},
		{broken, 2}, {s.Checks[1:], 0}, {append(s.Checks, broken[0]), 4},
	} {
		d := CopyDatabase{Checks: tc.checks}
		type memberProgress interface{ CompletedChecks() int }
		p, ok := interface{}(d).(memberProgress)
		if !ok {
			t.Fatal("copy member cannot report completed checks")
		}
		if n := p.CompletedChecks(); n != tc.want {
			t.Errorf("got %d completed checks for %+v, want %d", n, d, tc.want)
		}
	}
}

// These rows simulate a broken count projection using an actual PostgreSQL
// transaction. No SQL is supplied by the user. A follow-up read must work.
func TestReadCopyChecksCountStream(t *testing.T) {
	d := newDB(t, "")
	tx, _ := currentCatalog(t, d)
	const q = `SELECT i::text, n FROM unnest($2::bigint[]) WITH ORDINALITY AS input(n,i)
 ORDER BY i LIMIT $1`
	for _, bad := range [][]int64{{0}, {-1}, {2, 0}, {1, 1}, {1, 2}, {2, 3}, {2}} {
		rows, n, err := readPart(d.ctx, tx, []string{"object"}, q, bad)
		if err == nil || !strings.Contains(err.Error(), "count") || n != 0 || rows != nil {
			t.Errorf("accepted %v: %v, %d, %v", bad, rows, n, err)
		}
	}
	for _, n := range []int{0, 1, MaxRows, MaxRows + 1} {
		const good = `SELECT i::text, count(*) OVER () FROM generate_series(1,$2::int) i
 ORDER BY i LIMIT $1`
		rows, count, err := readPart(d.ctx, tx, []string{"object"}, good, n)
		if err != nil || count != n || len(rows) != min(n, MaxRows) ||
			(n > 0 && rows[0]["object"] != "1") {
			t.Errorf("lost valid observations for %d: %v, %d, %v", n, rows, count, err)
		}
	}
}
