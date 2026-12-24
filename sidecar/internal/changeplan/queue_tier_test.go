package changeplan

import "testing"

// The read and queue share one contract. No SQL is sent by this test.
// The engine lifecycle tests exercise the queue against PostgreSQL.
func TestQueueRiskMatchesStepContract(t *testing.T) {
	mismatch := analyzeStep(1)
	mismatch.ProposedSQL = terminateStep(1).ProposedSQL
	higher := terminateStep(1)
	higher.ProposedSQL = analyzeStep(1).ProposedSQL
	for name, tc := range map[string]struct {
		step Step
		want string
	}{
		"maintenance":  {analyzeStep(1), "safe"},
		"index":        {moderate(1), "moderate"},
		"terminate":    {terminateStep(1), "high"},
		"sql wins":     {mismatch, "high"},
		"type wins":    {higher, "high"},
		"unknown":      {Step{Kind: KindAction, ActionType: "unknown"}, "high"},
		"empty action": {Step{Kind: KindAction}, "high"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := stepRisk(tc.step); got != tc.want || got != string(StepRiskTier(tc.step)) {
				t.Fatalf("queue tier %q, expected %q", got, tc.want)
			}
		})
	}
}

func TestQueueRiskDecisionBounds(t *testing.T) {
	analyze := analyzeStep(1)
	terminate := terminateStep(2)
	for _, tc := range []struct {
		name       string
		types, sql []string
		want       bool
	}{
		{"no actions", nil, nil, false},
		{"missing sql", []string{analyze.ActionType}, nil, true},
		{"missing type", nil, []string{analyze.ProposedSQL}, true},
		{"over limit", []string{analyze.ActionType}, []string{""}, true},
		{"known sql", []string{analyze.ActionType}, []string{analyze.ProposedSQL}, false},
		{"later step", []string{analyze.ActionType, analyze.ActionType},
			[]string{analyze.ProposedSQL, terminate.ProposedSQL}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := highRiskDecision(tc.types, tc.sql); got != tc.want {
				t.Fatalf("high risk %v, want %v", got, tc.want)
			}
		})
	}
}
