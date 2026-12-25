//go:build reviewbench

package coordinator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func TestReviewBenchReferenceIOMatchesPostgres(t *testing.T) {
	c, _ := pilotDatabase(t)
	ctx := context.Background()
	_, err := c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly SET
  shared_blks_read=CASE WHEN exec_ms=100 THEN 7 ELSE 0 END,
  temp_blks_written=CASE WHEN exec_ms=100 THEN 0 ELSE 12 END`)
	if err != nil {
		t.Fatal(err)
	}
	p := evaluationPack(t, c, heldOutCases()[0])
	current := benchTrial{Facts: referenceFacts(t, &episode{Coordinator: c}, p)}
	current.Discovery, err = queryChange(ctx, histstore.Resolve(c.Pool))
	if err != nil {
		t.Fatal(err)
	}
	var rows struct {
		Hourly []map[string]json.RawMessage
	}
	err = json.Unmarshal(current.Facts["observations"], &rows)
	if err != nil || len(rows.Hourly) != 2 {
		t.Fatalf("missing pair: %v", err)
	}
	for i, r := range rows.Hourly {
		if string(r["shared_blks_read"]) != []string{"7", "0"}[i] ||
			string(r["temp_blks_written"]) != []string{"0", "12"}[i] {
			t.Fatalf("wrong block evidence %d: %v", i, r)
		}
	}
	if legacy, err := verifyReplayIO(current, current); err != nil || legacy {
		t.Fatalf("rejected matching observations %t: %v", legacy, err)
	}
}

// No concurrency or database dependencies. Compare independent immutable JSON values.
func TestRecordedBlockEvidence(t *testing.T) {
	t.Parallel()
	const complete = `{"hourly":[{"shared_blks_read":7,"temp_blks_written":0},
 {"shared_blks_read":0,"temp_blks_written":12}]}`
	trial := func(doc string) benchTrial {
		return benchTrial{Facts: map[string]json.RawMessage{"observations": json.RawMessage(doc)}}
	}
	current := trial(complete)
	old := trial(`{"hourly":[{},{}]}`)
	c := &Contrast{PriorReads: 7, RecentTemp: 12}
	current.Discovery.Contrast = c
	for _, source := range []benchTrial{old, current} {
		legacy, err := verifyReplayIO(source, current)
		if err != nil || legacy != (source.Discovery.Contrast == nil) {
			t.Fatalf("wrong source classification %t: %v", legacy, err)
		}
	}
	old.Discovery.Contrast = &Contrast{PriorReads: 8, RecentTemp: 12}
	if _, err := verifyReplayIO(old, current); err == nil {
		t.Fatal("accepted drift from a previously recorded contrast")
	}
	for _, doc := range []string{
		`{"hourly":[{},{}]}`, `{"hourly":[{"shared_blks_read":null},{}]}`,
		`{"hourly":[{"shared_blks_read":7},{"shared_blks_read":0}]}`,
		`{"hourly":[{"shared_blks_read":7,"temp_blks_written":0},
      {"shared_blks_read":0,"temp_blks_written":13}]}`,
		`{"hourly":[{"shared_blks_read":7,"temp_blks_written":0},
      {"shared_blks_read":-1,"temp_blks_written":12}]}`,
	} {
		if _, err := verifyReplayIO(current, trial(doc)); err == nil {
			t.Fatalf("accepted drift or missing current evidence %s", doc)
		}
	}
}
