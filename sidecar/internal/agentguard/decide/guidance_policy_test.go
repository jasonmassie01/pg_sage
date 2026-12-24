package decide

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/policy"
)

func TestGuidancePolicyUsesOneSafeExplanation(t *testing.T) {
	cfg, _ := fullConfig(activePrincipal())
	cfg.Environments = guidanceProd(envbind.ReasonBindingChanged,
		envbind.ReasonReceiptMismatch, "private-input")
	decider := New(cfg)
	gate := decider.Policy("private-invalid/target")
	result, level, stop := gate.Decide(t.Context(), migrationAction("optimize_query"))
	if !stop || level != 0 || result.Verdict != policy.VerdictBlocked ||
		result.Reason != policy.Reason(ReasonEnvCeiling) {
		t.Fatal("the executor gate no longer blocks a target above the profile")
	}
	msg := strings.ToLower(result.Detail)
	if !strings.Contains(msg, "different resource") || !strings.Contains(msg, "profile") ||
		strings.Count(msg, "fix:") != 1 || !strings.Contains(msg, "owner") ||
		strings.Contains(msg, "private") || strings.Contains(msg, "raise") {
		t.Error("policy denial lost its single safe remedy")
	}
	checkGuidance(t, decider.Decide(t.Context(), agentRead()), "different resource", "owner")
}

func TestGuidanceTypedFailuresAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		err   error
		cause string
	}{
		{envbind.ErrNoControl, "control database"},
		{envbind.ErrUnbound, "registration"},
		{envbind.ErrUnknownDatabase, "registration"},
	} {
		cfg, _ := fullConfig(activePrincipal())
		src := guidanceProd(envbind.ReasonReceiptMissing)
		src.value.Env = envbind.EnvBranch
		src.err = fmt.Errorf("private context %w", tc.err)
		cfg.Environments = src
		checkGuidance(t, decideWith(t, cfg, agentRead()), tc.cause, "operator")
		// A fresh, verified source must clear the previous denial completely.
		cfg.Environments = fakeEnvs{env: envbind.EnvBranch}
		got := decideWith(t, cfg, agentRead())
		wantAllowed(t, got, 3)
		if got.Detail != "" || got.Fix != "" || got.Env != envbind.EnvBranch {
			t.Fatal("stale denial survived a verified recovery")
		}
	}
}
