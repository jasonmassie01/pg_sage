package coordinator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// The adjacent comparison never substitutes the trailing mean for a prior hour.
// TestAdaptiveSignalToolsFailClosed races reads and covers malformed input.
func TestAdaptiveSignalUsesAdjacentMeansAndFreshEpoch(t *testing.T) {
	c, id := pilotDatabase(t)
	ctx := t.Context()
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("claim %v %v", e, err)
	}
	e.Discovery, err = queryChange(ctx, histstore.Resolve(c.Pool))
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"full", "sparse", "reset", "missing"} {
		if state != "full" {
			_, err = c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly
 SET calls=CASE WHEN $1::text='sparse' THEN 9 ELSE 100 END,epoch_break=$1='reset',
 pairs=CASE WHEN $1='missing' THEN 0 ELSE 5 END
 WHERE hour=$2::timestamptz-interval '2 hours'`, state, *e.Discovery.To)
			if err != nil {
				t.Fatal(err)
			}
		}
		raw, err := e.readProbe(ctx, "regression")
		var doc struct {
			Pair []struct {
				Calls int     `json:"calls"`
				Mean  float64 `json:"mean_ms"`
			} `json:"completed_pair"`
		}
		if err != nil || json.Unmarshal(raw, &doc) != nil ||
			strings.Contains(string(raw), e.Discovery.QueryID) {
			t.Fatalf("unexpected evidence %s %v", raw, err)
		}
		if state == "full" {
			if len(doc.Pair) != 2 || doc.Pair[0].Mean != 1 || doc.Pair[1].Mean != 2.5 ||
				doc.Pair[0].Calls != 100 || doc.Pair[1].Calls != 100 {
				t.Fatalf("lost comparison %s", raw)
			}
		} else if doc.Pair != nil {
			t.Fatalf("invented %s comparison %s", state, raw)
		}
	}
}
