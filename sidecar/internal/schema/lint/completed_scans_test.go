package lint

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

func TestRunnerReportsOnlyCompletedScans(t *testing.T) {
	cfg := config.DefaultConfig()
	r := NewRunner(nil, &cfg.SchemaLint, 170000, "one", func(string, string, ...any) {})
	if c := r.ReviewCoverage(); c.State != "" || !c.At.IsZero() {
		t.Fatal(c)
	}
	at := time.Now()
	for _, ok := range []bool{true, false, true} {
		r.recordScan(at, ok)
		c := r.ReviewCoverage()
		if !c.At.Equal(at) || (c.State == analyzer.CoverageSuccess) != ok || c.Producer != "schema_lint" {
			t.Fatal(c)
		}
	}
	cfg.SchemaLint.DisabledRules = []string{"no_row_key"}
	r = NewRunner(nil, &cfg.SchemaLint, 170000, "one", func(string, string, ...any) {})
	if c := r.ReviewCoverage(); c.State != analyzer.CoverageDisabled {
		t.Fatal(c)
	}
}
