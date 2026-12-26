package main

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The first analysis of a new install ends minutes before the next cycle.
// Home needs its time at once, or it says that checks are missing. The status
// lock is covered by the fleet package's concurrent readers.
func TestTheQuickRefreshReportsAFinishedAnalysis(t *testing.T) {
	targetDSN := testdb.CreateDatabase(t, "quick_analysis_target")
	state, input, userID := metaLifecycleFixture(t)
	preserveValueGlobals(t)
	prepareMetaGlobals(t)
	cfg.Mode = config.ModeMeta
	pool = state.Pool
	parsed, err := url.Parse(targetDSN)
	if err != nil {
		t.Fatal(err)
	}
	input.DatabaseName = strings.TrimPrefix(parsed.Path, "/")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := applyMetaDatabaseCreate(ctx, fleetMgr, state, input, userID); err != nil {
		t.Fatalf("register target: %v", err)
	}
	target := fleetMgr.GetInstance(input.Name)
	if target == nil || target.Pool == nil {
		t.Fatal("target runtime missing")
	}
	if err := target.Analyzer.CheckAgain(ctx); err != nil {
		t.Fatalf("analysis: %v", err)
	}
	at := target.Analyzer.LastSuccess()
	if msg := refreshFindingCounts(ctx, input.Name, ""); msg != "" {
		t.Fatalf("refresh: %s", msg)
	}
	if got := target.SnapshotStatus().AnalyzerLastRun; at.IsZero() || !got.Equal(at) {
		t.Fatalf("analyzer_last_run = %v after an analysis at %v", got, at)
	}
}
