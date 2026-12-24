//go:build reviewbench

package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

// replayReviewer serves one recorded conversation only. Its caller uses a
// single model run per episode. No provider, credential or network fallback.
type replayReviewer struct {
	turns []benchTurn
	used  int
	err   error
}

func (m *replayReviewer) ChatWithTools(_ context.Context, _ []llm.Message,
	tools []llm.ToolSpec, _ llm.ToolOptions) (llm.ToolResult, error) {
	if m.used >= len(m.turns) {
		m.err = errors.New("review requested more turns than recorded")
		return llm.ToolResult{}, m.err
	}
	turn := m.turns[m.used]
	var names []string
	for _, spec := range tools {
		names = append(names, spec.Name)
	}
	if !slices.Equal(names, turn.Offered) || turn.Failure != "" {
		m.err = errors.New("different tool profile or unavailable recorded response")
		return llm.ToolResult{}, m.err
	}
	m.used++
	return turn.Response, nil
}

func TestRecordedReviewerRejectsUnmatchedTurn(t *testing.T) {
	t.Parallel()
	response := llm.ToolResult{Content: "recorded response", Tokens: 210}
	tools := []llm.ToolSpec{{Name: "read_candidate"}}
	for _, tc := range []struct {
		name  string
		turns []benchTurn
		ok    bool
	}{
		{"empty", nil, false},
		{"different profile", []benchTurn{{Offered: []string{"submit_review"}}}, false},
		{"provider error", []benchTurn{{Offered: []string{"read_candidate"}, Failure: "timeout"}}, false},
		{"once", []benchTurn{{Offered: []string{"read_candidate"}, Response: response}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &replayReviewer{turns: tc.turns}
			got, err := m.ChatWithTools(context.Background(), nil, tools, llm.ToolOptions{})
			if tc.ok {
				if err != nil || got.Content != response.Content ||
					got.Tokens != response.Tokens || m.used != 1 {
					t.Fatalf("wrong replay: %+v %v", got, err)
				}
				got, err = m.ChatWithTools(context.Background(), nil, tools, llm.ToolOptions{})
			}
			if err == nil || m.err == nil || got.Content != "" || (!tc.ok && m.used != 0) {
				t.Fatalf("unexpected replay: %d %+v %v", m.used, got, err)
			}
		})
	}
}

// Rebuild the same dated pack in a fresh disposable database. Live telemetry
// probes execute again. The recorded model cannot adapt to their responses.
// Verify all source facts except the wall-clock hour of the two re-seeded rows.
func replayHeldOut(t *testing.T, source, dir string) {
	t.Helper()
	if !filepath.IsAbs(source) {
		t.Fatal("set REVIEWBENCH_REPLAY_DIR to absolute trial directory")
	}
	c, _ := pilotDatabase(t)
	for _, tc := range heldOutCases() {
		t.Run(tc.name, func(t *testing.T) {
			holdoutState(t, c, tc)
			for _, mode := range []string{"deterministic", "fixed", "adaptive"} {
				t.Run(mode, func(t *testing.T) {
					replayArm(t, c, tc, mode, source, dir)
				})
			}
		})
	}
}

func replayArm(t *testing.T, c *Coordinator, tc evalCase, mode, source, dir string) {
	t.Helper()
	name := tc.name + "-" + mode + ".json"
	recorded, err := os.ReadFile(filepath.Join(source, name))
	if err != nil {
		t.Fatal(err)
	}
	var prior benchTrial
	if err := json.Unmarshal(recorded, &prior); err != nil || prior.Mode != mode ||
		prior.Task != tc.name || prior.Analysis.Database != "fixture" || prior.Pack == "" {
		t.Fatalf("invalid synthetic trial %s: %v", name, err)
	}
	expect := mode == "adaptive" || (mode == "fixed" && prior.Candidates > 0)
	if expect != (prior.Request != nil) || expect != (len(prior.Turns) > 0) ||
		(expect && (prior.Model != benchModel || len(prior.Request.Hashes) != len(prior.Turns))) {
		t.Fatalf("incomplete source trial %s", name)
	}
	normalized, end := replayFacts(t, prior.Facts)
	p := evaluationPackAt(t, c, tc, end)
	reviewer := &replayReviewer{turns: prior.Turns}
	ep := claimComparison(t, c, p, mode, benchModel, reviewer)
	result := runLocalTrial(t, ep, tc, p, mode)
	legacyIO, err := verifyReplayIO(prior, result)
	if err != nil {
		t.Fatal(err)
	}
	result.IOOrigin = "source_and_replay"
	if legacyIO {
		result.IOOrigin = "replay_only"
	}
	observed, _ := projectedFacts(t, result.Facts, legacyIO)
	if !bytes.Equal(normalized, observed) || prior.Waiting != result.Waiting ||
		prior.Candidates != result.Candidates || prior.MaxCalls != result.MaxCalls ||
		prior.MaxSeconds != result.MaxSeconds || prior.MaxTokens != result.MaxTokens {
		t.Fatal("replayed evidence, candidate count, waiting state or budget changed")
	}
	if reviewer.err != nil || reviewer.used != len(prior.Turns) {
		t.Fatalf("consumed %d of %d responses: %v", reviewer.used, len(prior.Turns), reviewer.err)
	}
	if expect && (result.Request == nil || result.Request.ToolPolicy != modelpass.ToolPolicy ||
		len(result.Request.Hashes) != reviewer.used) {
		t.Fatal("replay did not persist the expected request trace")
	}
	saveReplay(t, dir, name, recorded, prior, result, reviewer.used)
}

func replayFacts(t *testing.T, facts map[string]json.RawMessage) ([]byte, time.Time) {
	t.Helper()
	return projectedFacts(t, facts, false)
}

func projectedFacts(t *testing.T, facts map[string]json.RawMessage,
	legacyIO bool) ([]byte, time.Time) {
	t.Helper()
	// Compare clocks relatively, retaining the original absolute dates for reviewers.
	facts = maps.Clone(facts)
	var observations map[string]json.RawMessage
	if err := json.Unmarshal(facts["observations"], &observations); err != nil {
		t.Fatal(err)
	}
	var hours []map[string]json.RawMessage
	if err := json.Unmarshal(observations["hourly"], &hours); err != nil || len(hours) != 2 {
		t.Fatalf("need two hourly observations: %v", err)
	}
	var end time.Time
	for i, row := range hours {
		var hour time.Time
		if err := json.Unmarshal(row["hour"], &hour); err != nil || hour.IsZero() ||
			(i > 0 && !hour.Equal(end)) {
			t.Fatalf("invalid recorded hour: %v", err)
		}
		end = hour.UTC().Add(time.Hour)
		delete(row, "hour")
		if legacyIO {
			delete(row, "shared_blks_read")
			delete(row, "temp_blks_written")
		}
	}
	var err error
	observations["hourly"], err = json.Marshal(hours)
	if err != nil {
		t.Fatal(err)
	}
	facts["observations"], err = json.Marshal(observations)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	return raw, end
}

func saveReplay(t *testing.T, dir, name string, recorded []byte,
	prior, result benchTrial, used int) {
	t.Helper()
	sourcePolicy := ""
	if prior.Request != nil {
		sourcePolicy = prior.Request.ToolPolicy
	}
	result.Analysis.Database = "fixture"
	result.Decision.Database = "fixture"
	out := map[string]any{
		"kind": "offline_response_replay", "task": result.Task, "mode": result.Mode,
		"source_policy": sourcePolicy, "policy": modelpass.ToolPolicy, "recorded_turns": used,
		"source_sha256": fmt.Sprintf("%x", sha256.Sum256(recorded)), "provider_calls": 0,
		"analysis": result.Analysis, "decision": result.Decision, "waiting": result.Waiting,
		"discovery": result.Discovery, "facts": result.Facts, "signals": result.Signals,
		"source_pack": prior.Pack, "pack": result.Pack,
		"io_origin": result.IOOrigin, "matching_prompt_count": matchingPromptCount(prior, result),
		"max_calls": result.MaxCalls, "max_tokens": result.MaxTokens,
		"max_seconds": result.MaxSeconds,
	}
	if result.Discovery.RecentExecMS != nil && result.Discovery.QueryID != "" {
		out["ratio"] = result.Discovery.Ratio
	}
	if p := result.Discovery.Pilot; p != nil {
		p.Database, p.PhysicalDatabase = "fixture", "fixture"
		out["pilot_status"] = p.Status
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
