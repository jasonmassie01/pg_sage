package analyzer

import (
	"encoding/json"
	"testing"
	"time"
)

func TestObjectEpochUnused(t *testing.T) {
	for _, scans := range []int64{0, 4} {
		for name, tc := range map[string]struct {
			object, db time.Duration
			want       bool
		}{
			"exact":          {-7 * day, -9 * day, true},
			"just inside":    {-7*day + time.Microsecond, -9 * day, false},
			"future":         {time.Hour, -10 * day, false},
			"later database": {-11 * day, -6 * day, false},
			"older object":   {-10 * day, -8 * day, true},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				now := resetT
				s := resetSnap(scans, 20, now.Add(tc.db))
				last := now.Add(-20 * day)
				if scans > 0 {
					s.Indexes[0].LastIdxScan = &last
				}
				b, err := json.Marshal(map[string]time.Time{"stats_reset": now.Add(tc.object)})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(b, &s.Indexes[0]); err != nil {
					t.Fatal(err)
				}
				e := resetExtras(now.Add(-30*day), &now)
				got := ruleUnusedIndexes(s, nil, unusedCfg(), e)
				if !tc.want {
					if len(got) > 0 {
						t.Errorf("scans=%d: drop proposed across reset", scans)
					}
					return
				}
				want := now.Add(max(tc.object, tc.db)).UTC().Format(time.RFC3339)
				if len(got) != 1 || got[0].Detail["stats_epoch"] != want ||
					got[0].Detail["unused_since"] != want {
					t.Errorf("scans=%d: got %+v want epoch %v", scans, got, want)
				}
			})
		}
	}
}
