package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/verify/backtest"
)

// No concurrent access tests: the generator is a one-shot build tool over
// deterministic fixtures.

func TestBacktestDocIsCommittedAndCurrent(t *testing.T) {
	got, err := Render(fixtureResults(t))
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "generated",
		"verifier-backtest.md"))
	if err != nil {
		t.Fatalf("read the checked-in page: %v", err)
	}
	if strings.ReplaceAll(string(raw), "\r\n", "\n") != got {
		t.Fatal("docs/generated/verifier-backtest.md is stale: run " +
			"`go run ./cmd/gen_verifier_backtest` from sidecar/")
	}
	for _, name := range backtest.FixtureNames {
		if !strings.Contains(got, "| `"+name+"` |") || !strings.Contains(got, "- `"+name+"`") {
			t.Errorf("the page does not list fixture %s", name)
		}
	}
}

func TestBacktestDoc_V2AtOrBelowFivePercentOnEveryFixture(t *testing.T) {
	results := fixtureResults(t)
	if len(results) != len(backtest.FixtureNames) {
		t.Fatalf("%d results, want %d", len(results), len(backtest.FixtureNames))
	}
	for name, r := range results {
		if r.V2.FPRate() > backtest.GateMaxFPRate {
			t.Errorf("%s: v2 rate %s above 5%%", name, backtest.Pct(r.V2.FPRate()))
		}
	}
}

func TestBacktestGen_CheckAndBadFlags(t *testing.T) {
	run := func(args []string) error {
		return run(args, func(context.Context) (map[string]backtest.Result, error) {
			m := map[string]backtest.Result{}
			for _, name := range backtest.FixtureNames {
				m[name] = backtest.Result{}
			}
			return m, nil
		})
	}
	stale := filepath.Join(t.TempDir(), "stale.md")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-check", "-out", stale}); err == nil ||
		!strings.Contains(err.Error(), "is stale") {
		t.Fatalf("-check on a stale file = %v", err)
	}
	fresh := filepath.Join(t.TempDir(), "sub", "fresh.md")
	if err := run([]string{"-out", fresh}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := run([]string{"-check", "-out", fresh}); err != nil {
		t.Fatalf("-check on a fresh file = %v", err)
	}
	if err := run([]string{"-check", "-out", filepath.Join(t.TempDir(), "none.md")}); err == nil {
		t.Fatal("-check on a missing file passed")
	}
	if err := run([]string{"-nope"}); err == nil {
		t.Fatal("an unknown flag was accepted")
	}
}

var loadResults = sync.OnceValues(func() (map[string]backtest.Result, error) {
	return Results(context.Background())
})

func fixtureResults(t *testing.T) map[string]backtest.Result {
	t.Helper()
	got, err := loadResults()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestBacktestGen_ErrorAndEmptyData(t *testing.T) {
	sentinel := errors.New("fixture unavailable")
	err := run(nil, func(context.Context) (map[string]backtest.Result, error) { return nil, sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("lost failure: %v", err)
	}
	if s, err := Render(nil); err == nil || s != "" {
		t.Fatalf("missing fixture set: %q %v", s, err)
	}
}
