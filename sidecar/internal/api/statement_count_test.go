package api

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/selfcost"
)

// The cost view is an immutable snapshot. Per-database scope is enforced by the route.
func TestSelfCostShowsOwnEntryCountWithoutPriorWindow(t *testing.T) {
	v := footprintView("db", analyzer.SelfFootprint{}, config.DefaultConfig())
	if v.StatementEntries != nil {
		t.Fatal("unknown count displayed as zero")
	}
	cur := selfcost.Reading{At: time.Now(), StatementsKnown: true, Statements: map[selfcost.StatementKey]selfcost.StatementCounters{
		{QueryID: 1}: {}, {QueryID: 2}: {},
	}}
	cost := selfcost.Between(selfcost.Reading{}, cur, time.Minute)
	v = footprintView("db", analyzer.SelfFootprint{Cost: cost}, config.DefaultConfig())
	if v.StatementEntries == nil || *v.StatementEntries != 2 || v.Known.Window {
		t.Fatalf("statement entries %+v", v)
	}
}
