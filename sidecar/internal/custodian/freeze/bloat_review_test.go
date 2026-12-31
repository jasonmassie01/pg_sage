package freeze

import (
	"math"
	"strings"
	"testing"
)

// Pure advice, without concurrency or state. The custodian's database tests
// cover catalog reads, physical confirmation and timeout fallback.
func TestBloatReviewKeepMeasurementSeparate(t *testing.T) {
	for _, source := range []string{BloatSourceEstimate, BloatSourcePgstattuple} {
		for _, available := range []bool{false, true} {
			in := bloatInput(0.5, gib)
			in.Schema, in.Table = "app", `Orders "Q1"`
			in.BloatSource, in.PGRepackAvailable = source, available
			got, err := PlanResponse(in)
			if err != nil || got.SQL != "" || got.Evidence["bloat_source"] != source {
				t.Fatalf("source %s, provider %v: %#v, %v", source, available, got, err)
			}
			words := []string{`"app"."Orders ""Q1"""`, "50%", "VACUUM", "reuse", "pg_repack"}
			if source == BloatSourceEstimate {
				words = append(words, "catalog", "verify")
			} else {
				words = append(words, "pgstattuple_approx", "recheck")
			}
			if available {
				words = append(words, "disk", "lock")
			} else {
				words = append(words, "unavailable")
			}
			for _, word := range words {
				if !strings.Contains(got.Plan, word) || strings.Contains(got.Plan, "--table=") {
					t.Errorf("want %q and no command, got %q", word, got.Plan)
					break
				}
			}
		}
	}
}

func TestBloatReviewBadMeasurements(t *testing.T) {
	for _, bad := range []float64{-1, math.Inf(1), math.NaN()} {
		if ratio, known := EstimatedBloat(4000, &bad); known || ratio != 0 {
			t.Errorf("expected pages %v gave %v known %v", bad, ratio, known)
		}
		in := bloatInput(bad, gib)
		got, err := PlanResponse(in)
		if err == nil || !strings.Contains(err.Error(), "ratio") || got.Kind != "" {
			t.Errorf("ratio %v: %#v, %v", bad, got, err)
		}
	}
}
