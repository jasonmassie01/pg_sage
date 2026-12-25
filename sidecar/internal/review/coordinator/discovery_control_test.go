//go:build reviewbench && reviewinputs

package coordinator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/report"
)

// This unscored control isolates the deterministic discovery and signal stages.
// It never invokes a provider and never joins the blinded three-arm panel.
func TestDiscoveryControl(t *testing.T) {
	dir := os.Getenv("REVIEWBENCH_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("set REVIEWBENCH_DIR to an absolute path")
	}
	root := filepath.Clean(dir) + "-control"
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	c, _ := pilotDatabase(t)
	for _, tc := range heldOutCases() {
		t.Run(tc.name, func(t *testing.T) {
			holdoutState(t, c, tc)
			p := evaluationPack(t, c, tc)
			ep := claimComparison(t, c, p, "adaptive", "", nil)
			trial := runLocalTrial(t, ep, tc, p, "adaptive")
			trial.Mode = "discovery_only"
			if trial.Model != "" || trial.Request != nil || trial.Usage.Runs != 0 ||
				trial.Analysis.ModelPass != report.PassSkipped || trial.ReservedTokens != 0 ||
				len(trial.Decision.Advice) != trial.Candidates {
				t.Fatal("unexpected model activity or missing deterministic advice")
			}
			v, err := Latest(context.Background(), c.Pool, c.Database)
			if err != nil || v == nil || v.RunID != ep.RunID {
				t.Fatalf("control report: %v", err)
			}
			signals := map[string]Signal{}
			for _, stage := range v.Stages {
				if stage.Name != "vacuum_debt" && stage.Name != "index_retirement" {
					continue
				}
				var s Signal
				if err := json.Unmarshal(stage.Output, &s); err != nil || s.Topic != stage.Name ||
					s.State == "" || s.Formula == "" {
					t.Fatalf("invalid signal: %+v %v", s, err)
				}
				signals[s.Topic] = s
			}
			if len(signals) != 2 {
				t.Fatal("missing control signal")
			}
			writeInput(t, root, "discovery", "outcomes", tc.name, map[string]any{
				"trial": trial, "signals": signals})
		})
	}
}
