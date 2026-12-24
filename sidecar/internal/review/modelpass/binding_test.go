package modelpass

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Immutable evidence, no database or model calls. Parallel subtests share the same facts.
func TestReviewBindsNumbersToCitedMeasurements(t *testing.T) {
	in := input(t, "db1")
	a := aliasOf(t, in, "index/idx/public.t_a")
	b := aliasOf(t, in, "index/idx/public.t_b")
	for _, tc := range []struct {
		text    string
		aliases []string
		valid   bool
	}{
		{"public.t_a holds 8192 bytes", []string{a, b}, true},
		{"public.t_a holds 16384 bytes", []string{a, b}, false},
		{"public.t_a had 8192 scans", []string{a}, false},
		{"public.t_a had 0 scans", []string{b}, false},
		{"public.t_b had 0 scans", []string{b}, false},
		{"it had 0 scans", []string{a, b}, false},
		{"it had 0 scans", []string{b}, false},
		{"public.t_a p99 was 8192 ms", []string{a}, false},
		{"public.t_a has 0 scans due to bloat", []string{a}, false},
		{"public.t_a holds 8,192 bytes", []string{a}, false},
		{"public.t_a holds ０ bytes", []string{a}, false},
		{"public.t_a holds 0 bytes", []string{a}, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			ans := keepRanked(t, in, "t_a")
			ans.Ranking[0].Claims = append(ans.Ranking[0].Claims, claim(tc.text, tc.aliases...))
			rep, err := Review(t.Context(), settings(1, "majority"), deps(always(ans), nil), in)
			if err != nil || rep.ModelPass != report.PassDone || ids(rep.Ranked) != "t_a" {
				t.Fatalf("model pass %s, ranking %s: %v", rep.ModelPass, ids(rep.Ranked), err)
			}
			if hasDroppedClaim(rep, tc.text, agentloop.DropUngrounded) == tc.valid {
				t.Fatalf("valid=%v, dropped=%+v", tc.valid, rep.DroppedClaims)
			}
		})
	}
}

func TestReviewChecksEditorialNumbersAndAggregateCardinality(t *testing.T) {
	in := input(t, "db1")
	a := aliasOf(t, in, "index/idx/public.t_a")
	ans := keepRanked(t, in, "t_a", "t_b")
	cited := []agentloop.Claim{claim("public.t_a had 0 scans", a)}
	ans.Report = []reportItem{{Dimension: "indexes", Text: "Two indexes had 0 scans.", Claims: cited}}
	ans.Hypotheses = []hypothesis{
		{Title: "8192 scans", Kind: "advice", Target: "public.t_a", Claims: cited},
		{Title: "read", Kind: "advice", Target: "8192 scans", Claims: cited},
		{Title: "read", Kind: "8192 scans", Target: "public.t_a", Claims: cited},
	}
	ans.Ranking[0].Attack = "it has 8192 scans"
	rep, err := Review(t.Context(), settings(1, "majority"), deps(always(ans), nil), in)
	if err != nil || len(rep.Ranked) != 2 || rep.Ranked[0].Attack != "" ||
		len(rep.Hypotheses) != 0 || rep.Sections[0].Origin != report.OriginDeterministic ||
		!hasRejection(rep, "ungrounded report text") || !hasRejection(rep, "ungrounded hypothesis") {
		t.Fatalf("sections %+v, hypotheses %+v, ranked %+v: %v",
			rep.Sections, rep.Hypotheses, rep.Ranked, err)
	}
}
