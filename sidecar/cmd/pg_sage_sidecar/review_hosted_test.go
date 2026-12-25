//go:build reviewbench && providerlive

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

// TestHostedScheduledDiscovery sends one synthetic, pseudonymized model pack
// through the real Review scheduler. Only the selected provider receives
// the key. The fixture owns its isolated database. No proposal handoff, clone,
// or mutation is enabled. Deterministic fallback must not pass this check.
// Concurrent, malformed and timeout cases use the local scheduled fixtures.
func TestHostedScheduledDiscovery(t *testing.T) {
	switch os.Getenv("SAGE_TEST_REVIEW_PROVIDER") {
	case "gemini":
		runHostedDiscovery(t, "https://generativelanguage.googleapis.com/v1beta/openai",
			"gemini-", os.Getenv("GEMINI_API_KEY"))
	case "openai":
		runHostedDiscovery(t, "https://api.openai.com/v1", "gpt-", os.Getenv("OPENAI_API_KEY"))
	default:
		t.Fatal("set SAGE_TEST_REVIEW_PROVIDER to gemini or openai")
	}
}

func runHostedDiscovery(t *testing.T, endpoint, prefix, key string) {
	t.Helper()
	model := os.Getenv("SAGE_TEST_REVIEW_MODEL")
	if key == "" || !regexp.MustCompile("^"+prefix+`[a-z0-9.-]{1,62}$`).MatchString(model) {
		t.Fatal("hosted review requires the provider key and a matching SAGE_TEST_REVIEW_MODEL")
	}
	useSignerGlobals(t, "standalone", rand.Text())
	rt := hostedBoundary(t)
	checkHostedPlatform(t, rt)
	steadyHours(t, rt)
	rt.cfg.Review.DeepReview.ProposalsEnabled = false
	rt.cfg.Review.DeepReview.CloneExperiments = false
	rt.cfg.Review.DeepReview.MaxSteps = 3
	rt.cfg.Review.DeepReview.MaxTokens = 30000
	rt.cfg.Review.ModelPass = config.ReviewModelPassOn
	rt.cfg.Review.HashIdentifiers = true
	rt.cfg.LLM.ReviewLLM.MaxOutputTokens = 3072
	cfg := config.LLMConfig{Enabled: true, APIKey: key, TimeoutSeconds: 45,
		Endpoint: endpoint,
		Model:    model, TokenBudgetDaily: 30000}
	client := llm.New(&cfg, func(string, string, ...any) {})
	rt.llmManager = llm.NewManager(nil, nil, false).WithReview(client)
	v := scheduleBoundary(t, rt, 18)
	requireNoChanges(t, rt, v)
	records, err := modelpass.NewStore(rt.spec.Pool).ListRuns(rt.ctx, v.RunID)
	if err != nil || len(records) != 1 {
		t.Fatalf("expected one model receipt, got %d", len(records))
	}
	r := records[0]
	t.Logf("hosted model %s, state=%s class=%s input=%d output=%d",
		model, r.Status, r.ErrorClass, v.Usage.InputTokens, v.Usage.OutputTokens)
	total := v.Usage.InputTokens + v.Usage.OutputTokens
	if r.Model != model || r.PromptVersion != modelpass.DiscoveryVersion || r.PackHash == "" ||
		r.Status != "done" || v.Usage.Runs != 1 || v.Usage.InputTokens <= 0 ||
		v.Usage.OutputTokens <= 0 ||
		total > 30000 || v.RemainingTokens != 0 || v.RemainingCalls < 0 {
		t.Fatalf("hosted discovery was not verified within the reserved budget (%s)",
			hostedStop(r.Reason))
	}
	requireReviewStage(t, v, "model", "done")
	checkHostedTrace(t, v, r)
	noReviewEffect(t, rt)
}

// Remote schema migrations comprise hundreds of statements. Give setup and
// the hosted run separate deadlines without changing the scheduler's budget.
func hostedBoundary(t *testing.T) *databaseRuntime {
	t.Helper()
	rt := boundaryRuntime(t, "synthetic_discovery")
	if os.Getenv("SAGE_TEST_REVIEW_PLATFORM") == "" {
		return rt
	}
	ctx, cancel := context.WithTimeout(t.Context(), modelpass.DefaultBudget.Wall)
	t.Cleanup(cancel)
	rt.ctx = ctx
	return rt
}

// Report the loop outcome without echoing provider messages or database details.
func hostedStop(reason string) string {
	if strings.HasPrefix(reason, "the run stopped: ") {
		stop := strings.TrimPrefix(reason, "the run stopped: ")
		code, _, _ := strings.Cut(stop, " ")
		if regexp.MustCompile(`^[a-z_]{1,30}$`).MatchString(code) {
			return code
		}
	}
	if strings.HasPrefix(reason, "the run ended: ") {
		return "run error"
	}
	return "invalid receipt or answer"
}

// The ordinary fixture uses generic PostgreSQL. A managed run must identify
// the expected database platform from the live connection before model access.
func checkHostedPlatform(t *testing.T, rt *databaseRuntime) {
	t.Helper()
	want := os.Getenv("SAGE_TEST_REVIEW_PLATFORM")
	if want == "" {
		return
	}
	got, err := detectCloudEnvContext(rt.ctx, rt.spec.Pool)
	if err != nil || got == providerUnknown || got != want {
		t.Fatalf("expected review platform %q, detected %q (probe error=%t)", want, got, err != nil)
	}
	rt.provider = got
	t.Logf("CHECK-REVIEW-01: PASS detected platform=%s", got)
}

// The model may abstain. Count reads separately so one answer never counts
// as evidence of an adaptive tool round trip.
func checkHostedTrace(t *testing.T, v *coordinator.View, r modelpass.RunRecord) {
	t.Helper()
	s := requireReviewStage(t, v, "model_request_1", "done")
	var trace modelpass.Trace
	if err := json.Unmarshal(s.Output, &trace); err != nil ||
		trace.ToolPolicy != modelpass.ToolPolicy || trace.MaxTokens != 30000 ||
		trace.MaxSteps != 3 || trace.StepTokens != 3072 || trace.PackHash != r.PackHash ||
		trace.Model != r.Model || trace.PromptVersion != r.PromptVersion ||
		trace.Status != r.Status || len(trace.ProviderHash) != 64 ||
		len(trace.Hashes) < 1 || len(trace.Hashes) > trace.MaxSteps ||
		(trace.RevisionHash != "" && len(trace.RevisionHash) != 64) {
		t.Fatal("missing or inconsistent hosted model provenance")
	}
	for _, hash := range trace.Hashes {
		if len(hash) != 64 {
			t.Fatal("missing hosted prompt digest")
		}
	}
	var history, probes int
	for _, stage := range v.Stages {
		if stage.State != "done" {
			continue
		}
		if strings.HasPrefix(stage.Name, "history_") {
			history++
		}
		if strings.HasPrefix(stage.Name, "probe_") {
			probes++
		}
	}
	t.Logf("hosted trace turns=%d revision=%t history=%d probes=%d",
		len(trace.Hashes), trace.RevisionHash != "", history, probes)
}
