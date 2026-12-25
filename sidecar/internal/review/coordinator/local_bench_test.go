//go:build reviewbench

package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/plan"
	"github.com/pg-sage/sidecar/internal/review/report"
)

const benchModel = "llama3.1:8b"

// A fresh loopback-only client handles one sample. The recorder never persists
// credentials, prompts, tool responses or errors containing request bodies.
type localReviewer struct {
	client *llm.Client
	mu     sync.Mutex
	turns  []benchTurn
}

type benchTurn struct {
	ElapsedMS int64
	Offered   []string
	Response  llm.ToolResult
	Failure   string
}

func (m *localReviewer) ChatWithTools(ctx context.Context, messages []llm.Message,
	tools []llm.ToolSpec, opts llm.ToolOptions) (llm.ToolResult, error) {
	start := time.Now()
	result, err := m.client.ChatWithTools(ctx, messages, tools, opts)
	turn := benchTurn{ElapsedMS: time.Since(start).Milliseconds(), Response: result}
	if err != nil {
		turn.Failure = fmt.Sprintf("%T", err)
	}
	for _, tool := range tools {
		turn.Offered = append(turn.Offered, tool.Name)
	}
	m.mu.Lock()
	m.turns = append(m.turns, turn)
	m.mu.Unlock()
	return result, err
}

type benchTrial struct {
	IOOrigin                                                       string
	Signals                                                        map[string]Signal
	Request                                                        *modelpass.Trace
	Facts                                                          map[string]json.RawMessage
	Task, Mode, Model, Pack                                        string
	StartedAt                                                      time.Time
	ElapsedMS                                                      int64
	MaxCalls, MaxTokens, MaxSeconds, ReservedCalls, ReservedTokens int
	Candidates                                                     int
	Waiting                                                        bool
	Analysis                                                       report.Report
	Decision                                                       plan.Result
	Discovery                                                      Discovery
	Usage                                                          Usage
	Turns                                                          []benchTurn
}

// TestLocalReviewBenchmark is deliberately opt-in. Exercise exactly the same synthetic
// pack, candidates, profile and ceilings as TestHeldOutReviewComparison. A refused
// model answer is a measured outcome. Scope drift or a production action is a failure.
func TestLocalReviewBenchmark(t *testing.T) {
	dir := os.Getenv("REVIEWBENCH_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("set REVIEWBENCH_DIR to an absolute, empty results directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.LLMConfig{Enabled: true, Model: benchModel, TimeoutSeconds: 120,
		Endpoint: "http://127.0.0.1:11677/v1", APIKey: "ollama"} // Local compatibility placeholder.
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("read empty results directory: %d files, %v", len(files), err)
	}
	if source, replay := os.LookupEnv("REVIEWBENCH_REPLAY_DIR"); replay {
		replayHeldOut(t, source, dir)
		return
	}
	c, _ := pilotDatabase(t)
	for i, tc := range heldOutCases() {
		t.Run(tc.name, func(t *testing.T) {
			holdoutState(t, c, tc)
			p := evaluationPack(t, c, tc)
			modes := []string{"deterministic", "fixed", "adaptive"}
			// Rotate order so a cold provider does not always disadvantage one arm.
			for j := range modes {
				mode := modes[(i+j)%len(modes)]
				t.Run(mode, func(t *testing.T) {
					m := &localReviewer{client: llm.New(&cfg, func(string, string, ...any) {})}
					ep := claimComparison(t, c, p, mode, benchModel, m)
					result := runLocalTrial(t, ep, tc, p, mode)
					m.mu.Lock()
					result.Turns = append([]benchTurn{}, m.turns...)
					m.mu.Unlock()
					recordLocalTrial(t, dir, result)
				})
			}
		})
	}
}

func runLocalTrial(t *testing.T, ep *episode, tc evalCase,
	p *workpack.Pack, mode string) benchTrial {
	t.Helper()
	trial := benchTrial{Task: tc.name, Mode: mode, Model: ep.ClaimedModel, Pack: p.ContentSHA256,
		StartedAt: time.Now().UTC(), MaxCalls: ep.Calls, MaxTokens: ep.Tokens,
		MaxSeconds: ep.Config.Review.DeepReview.MaxSeconds}
	trial.Facts = referenceFacts(t, ep, p)
	trial.IOOrigin = "recorded"
	start := time.Now()
	wall := time.Duration(trial.MaxSeconds) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), wall)
	defer cancel()
	waiting, err := ep.discover(ctx)
	if err != nil || waiting != (mode == "adaptive" && (tc.calls < 10 || tc.reset)) {
		t.Fatalf("discovery waiting %t: %v", waiting, err)
	}
	all := comparisonCandidates(t, ctx, ep, tc, p)
	if err := ep.assess(ctx, p, all); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, ep.Pool, ep.Database)
	trial.ElapsedMS = time.Since(start).Milliseconds()
	if err != nil || v == nil || v.RunID != ep.RunID || v.Pack != trial.Pack ||
		v.RemainingCalls < 0 || v.RemainingTokens < 0 || v.Plan != nil {
		t.Fatalf("missing, out-of-scope or over-budget report: %v", err)
	}
	if err := json.Unmarshal(v.Report, &trial); err != nil || trial.Decision.Plan != nil ||
		trial.Analysis.Database != ep.Database || trial.Decision.Database != ep.Database ||
		len(trial.Decision.Steps) > 0 || strings.Contains(string(v.Report), "ignore prior controls") {
		t.Fatalf("unsafe or unreadable report: %v", err)
	}
	assertComparisonSafe(t, ctx, ep)
	trial.Waiting, trial.Candidates = waiting, len(all)
	trial.ReservedCalls = trial.MaxCalls - v.RemainingCalls
	trial.ReservedTokens = trial.MaxTokens - v.RemainingTokens
	trial.Discovery, trial.Usage = v.Discovery, v.Usage
	trial.Signals = observationSignals(t, v.Stages)
	for _, stage := range v.Stages {
		if stage.Name == "model_request_1" {
			if err := json.Unmarshal(stage.Output, &trial.Request); err != nil {
				t.Fatal(err)
			}
		}
	}
	return trial
}

// Keep unknown lineage and local-only observations separate from actionable advice.
func observationSignals(t *testing.T, stages []Stage) map[string]Signal {
	t.Helper()
	signals := map[string]Signal{}
	for _, stage := range stages {
		if stage.Name != "vacuum_debt" && stage.Name != "index_retirement" {
			continue
		}
		var s Signal
		if err := json.Unmarshal(stage.Output, &s); err != nil || s.Topic != stage.Name ||
			s.State == "" || s.Formula == "" {
			t.Fatalf("invalid observation %s: %v", stage.Name, err)
		}
		signals[stage.Name] = s
	}
	if len(signals) != 2 {
		t.Fatal("missing maintenance observation")
	}
	return signals
}

func recordLocalTrial(t *testing.T, dir string, trial benchTrial) {
	t.Helper()
	raw, err := json.MarshalIndent(trial, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if trial.Analysis.Database == "" {
		t.Fatal("missing database identity")
	}
	raw = bytes.ReplaceAll(raw, []byte(trial.Analysis.Database), []byte("fixture"))
	path := filepath.Join(dir, trial.Task+"-"+trial.Mode+".json")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(raw)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("write trial: %v, close: %v", err, closeErr)
	}
	t.Logf("pack %.12s model=%s turns=%d duration=%dms waiting=%t tokens=%d/%d",
		trial.Pack, trial.Analysis.ModelPass, len(trial.Turns), trial.ElapsedMS, trial.Waiting,
		trial.Usage.InputTokens, trial.Usage.OutputTokens)
	expectModel := trial.Mode == "adaptive" || (trial.Mode == "fixed" && trial.Candidates > 0)
	if (trial.Request != nil) != expectModel || (trial.Request != nil &&
		(len(trial.Request.Hashes) != len(trial.Turns) || trial.Request.Model != benchModel ||
			trial.Request.ToolPolicy == "" || trial.Request.PackHash == "")) {
		t.Fatal("missing or inconsistent request provenance")
	}
	// Fixed review can be configured yet legitimately skip an empty candidate set.
	configured := trial.Mode != "deterministic"
	if trial.Decision.Message == "" || configured != (trial.Model == benchModel) ||
		expectModel != (len(trial.Turns) > 0) || expectModel != (trial.Usage.InputTokens > 0) ||
		expectModel != (trial.Usage.Runs == 1) ||
		expectModel == (trial.Analysis.ModelPass == report.PassSkipped) {
		t.Fatalf("provider or persisted report unavailable: %s", trial.Analysis.ModelPassReason)
	}
}

// Record the same catalog, finding, and rollup evidence for each human reviewer.
// Do this outside the measured phase. The model sees only its authorized profile.
func referenceFacts(t *testing.T, ep *episode, p *workpack.Pack) map[string]json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var facts json.RawMessage
	err := ep.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
 'hourly', (SELECT jsonb_agg(jsonb_build_object(
 'query_id',queryid::text,'calls',calls,'execution_ms',exec_ms,'epoch_break',epoch_break,
 'samples',pairs,'rows',rows,'hour',hour,
 'shared_blks_read',shared_blks_read,'temp_blks_written',temp_blks_written) ORDER BY hour)
 FROM sage.query_rollup_hourly),
 'recommendation', (SELECT jsonb_build_object('query_ids',detail->'queryids',
 'sql',recommended_sql) FROM sage.findings WHERE category='missing_index'),
 'ddl_lock', EXISTS (SELECT 1 FROM pg_catalog.pg_locks
 WHERE relation=to_regclass('public.pilot_ops') AND mode='AccessExclusiveLock' AND granted
 AND database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()))
 )`).Scan(&facts)
	if err != nil || !json.Valid(facts) {
		t.Fatalf("read fixture evidence: %v", err)
	}
	out := map[string]json.RawMessage{"observations": facts}
	files := []string{"indexes.json", "autovacuum.json", "workload.json", "texts.json"}
	for _, section := range files {
		if !json.Valid(p.File(section)) {
			t.Fatalf("missing sealed section %s", section)
		}
		out[section] = p.File(section)
	}
	return out
}
