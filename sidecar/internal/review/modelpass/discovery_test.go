package modelpass

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// A pass is read-only. The scripted provider already serializes concurrent calls.
func TestDiscoveryZeroCandidatesIsExplicit(t *testing.T) {
	in := input(t, "db")
	in.Candidates = nil
	s := settings(1, config.ReviewConsensusMajority)
	m := always(answer{Ranking: []rankItem{}})
	d := deps(m, &memStore{})
	r, err := Review(context.Background(), s, d, in)
	if err != nil || r.ModelPass != report.PassSkipped || m.count() != 0 {
		t.Fatalf("default %+v %v", r, err)
	}
	in.Discovery = true
	r, err = Review(context.Background(), s, d, in)
	if err != nil || r.ModelPass != report.PassDone || m.count() != 1 || len(r.Ranked) != 0 {
		t.Fatalf("discovery %+v %v calls %d", r, err, m.count())
	}
}
