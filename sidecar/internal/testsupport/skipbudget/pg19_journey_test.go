package skipbudget

import (
	"os"
	"strings"
	"testing"
)

// The hosted runners exercise the paid opt-outs in the actual e2e stream.
// Pure policy tests use the repository rules and independent in-memory streams.
func TestPG19JourneyBudget(t *testing.T) {
	body, err := os.ReadFile("../../../.skip-allowlist")
	if err != nil {
		t.Fatal(err)
	}
	rules := mustRules(t, string(body))
	for _, major := range []int{14, 15, 16, 17, 18, 19, 20} {
		r, err := Check(strings.NewReader(liveModelOptOuts()), rules, Options{PG: major})
		if err != nil || r.Skipped != 7 {
			t.Fatalf("PG%d: lost opt-outs: %+v %v", major, r, err)
		}
		allowed := 0
		if major == 17 || major == 19 {
			allowed = 7
		}
		if len(r.Allowed) != allowed || len(r.Violations) != 7-allowed {
			t.Errorf("PG%d: allowed %d, refused %d", major, len(r.Allowed), len(r.Violations))
		}
	}
}

func liveModelOptOuts() string {
	const disabled = "PG_SAGE_LIVE_LLM=1 not set: live LLM tests are opt-in"
	const absent = "SAGE_LLM_API_KEY not set, skipping live LLM test"
	stream := e2eSkip("TestTuningAgentLive", disabled)
	for _, name := range []string{
		"BasicChat", "BriefingGeneration", "OptimizerIndexRecommendation",
		"AdvisorVacuumRecommendation", "MarkdownWrappedJSON", "TokenBudgetTracking",
	} {
		stream += e2eSkip("TestLLM"+name, absent)
	}
	return stream
}

func e2eSkip(name, why string) string {
	return event("output", "e2e", name, "    example_test.go:21: "+why+"\n") +
		event("skip", "e2e", name, "")
}

func TestPG19JourneyBudgetPreservesFailures(t *testing.T) {
	body, err := os.ReadFile("../../../.skip-allowlist")
	if err != nil {
		t.Fatal(err)
	}
	rules := mustRules(t, string(body))
	const absent = "SAGE_LLM_API_KEY not set, skipping live LLM test"
	bad := e2eSkip("TestLLMBasicChat", "database is down") +
		e2eSkip("TestLLMCircuitBreakerBadEndpoint", absent) +
		e2eSkip("TestTuningAgentLive", "wrong version") +
		e2eSkip("TestLLMUnrelated", absent) + e2eSkip("TestJourney", absent)
	need, err := ParseRequirement("e2e TestJourney")
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{PG: 19, Require: []Requirement{need}}
	r, err := Check(strings.NewReader(bad), rules, opts)
	if err != nil || len(r.Violations) != 5 || len(r.Allowed) != 0 || len(r.Unmet) != 1 {
		t.Fatalf("bad skips or missing journey accepted: %+v, %v", r, err)
	}
}
