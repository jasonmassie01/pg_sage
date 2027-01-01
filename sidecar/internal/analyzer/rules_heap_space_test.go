package analyzer

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

func TestHeapSpaceReview(t *testing.T) {
	// No shared state. Parallel cases own their snapshots. The hosted shop
	// exercise separately checks real inputs and user-visible findings.
	for _, name := range []string{"threshold", "compact", "tiny", "unknown", "zero", "invalid",
		"stale", "toast", "internal", "busy", "modified", "urgent", "catalog", "reset", "renamed", "dropped"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pages := 65536.0
			h := probes.FreezeHorizon{Schema: "public", Table: "events", OID: 8, HeapBytes: 1 << 30,
				ExpectedPages: &pages, Pages: 131072, XIDMaxAge: 100}
			row := collector.TableStats{SchemaName: "public", RelName: "events", RelID: 8,
				RelPages: h.Pages, NLiveTup: 100}
			cur := &collector.Snapshot{}
			switch name {
			case "compact":
				pages++
			case "tiny":
				h.HeapBytes--
			case "unknown":
				h.ExpectedPages = nil
			case "zero":
				pages = 0
			case "invalid":
				pages = math.NaN()
			case "stale":
				row.RelPages++
			case "toast":
				h.ViaTOAST = true
			case "internal":
				h.Schema = "sage"
				row.SchemaName = "sage"
			case "busy":
				row.NDeadTup = 60
			case "modified":
				row.ModSinceAnalyze = 100
			case "urgent":
				h.XIDAge = 99
			case "catalog":
				h.UserCatalog = true
			case "reset":
				cur.StatsReset = true
			case "renamed":
				row.RelName = "other"
			case "dropped":
				row.RelID = 9
			}
			cur.Tables = []collector.TableStats{row}
			got := ruleHeapSpace(cur, nil, testConfig(), &RuleExtras{FreezeHorizons: []probes.FreezeHorizon{h}})
			if name != "threshold" {
				if len(got) != 0 {
					t.Errorf("unexpected advice: %+v", got)
				}
				return
			}
			checkHeapReview(t, got)
		})
	}
}

func checkHeapReview(t *testing.T, got []Finding) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("want one review: %+v", got)
	}
	f := got[0]
	if f.Category != "heap_space_review" || f.ObjectType != "table" ||
		f.ObjectIdentifier != "public.events" || f.Severity != "info" ||
		f.Detail["bloat_source"] != "estimate" || f.Detail["bloat_pct"] != 50.0 ||
		f.Detail["heap_bytes"] != int64(1<<30) || f.RecommendedSQL != "" ||
		!strings.Contains(f.Recommendation, "reuse") || !strings.Contains(f.Title, "estimate") {
		t.Errorf("wrong or actionable diagnosis: %+v", f)
	}
}

func TestHeapSpaceMissing(t *testing.T) {
	if len(ruleHeapSpace(nil, nil, nil, nil)) != 0 ||
		len(ruleHeapSpace(&collector.Snapshot{}, nil, testConfig(), &RuleExtras{})) != 0 {
		t.Fatal("absent samples produced advice")
	}
	a := freezeTestAnalyzer(&fakeHorizonSource{err: errors.New("no sample")})
	a.loadFreezeHorizons(context.Background())
	if !a.eval.failed["heap_space_review"] {
		t.Fatal("failed read could resolve a prior finding")
	}
}

// A gap is not evidence of recovery. A concurrent dense sample must still
// clear its own stale finding even while an unrelated heap lacks a reading.
func TestHeapSpaceCycleEvidence(t *testing.T) {
	for _, name := range []string{"reset", "no-estimate", "no-horizon", "churn", "invalid", "fresh",
		"no-table", "renamed-table", "compact-small"} {
		t.Run(name, func(t *testing.T) {
			a := freezeTestAnalyzer(nil)
			a.extras = &RuleExtras{}
			pages := 120000.0
			h := probes.FreezeHorizon{Schema: "public", Table: "events", OID: 8, HeapBytes: 1 << 30,
				ExpectedPages: &pages, Pages: 131072, XIDMaxAge: 100}
			row := collector.TableStats{SchemaName: "public", RelName: "events", RelID: 8,
				RelPages: h.Pages, NLiveTup: 100, TableBytes: h.HeapBytes}
			other := row
			other.RelID = 11
			other.RelName = "other"
			switch name {
			case "compact-small":
				row.TableBytes /= 3
				h.HeapBytes = row.TableBytes
				h.ExpectedPages = nil
			case "renamed-table":
				row.RelName = "moved"
			case "churn":
				row.ModSinceAnalyze = 50
			case "no-estimate":
				h.ExpectedPages = nil
			case "invalid":
				pages = math.Inf(1)
			}
			if name != "no-horizon" {
				a.extras.FreezeHorizons = []probes.FreezeHorizon{h}
			}
			cur := &collector.Snapshot{Tables: []collector.TableStats{row, other}, StatsReset: name == "reset"}
			if name == "no-table" {
				cur.Tables = cur.Tables[1:]
			}
			got := a.runSnapshotRules(cur, nil, true)
			const category = "heap_space_review"
			eligible := a.eval.resolvable(got)[category]
			kept := a.eval.kept(category)
			if eligible && !kept["public.other"] {
				t.Error("unobserved large heap could clear")
			}
			if clear := eligible && !kept["public.events"]; clear != (name == "fresh" || name == "compact-small") {
				t.Errorf("clear=%t eligible=%t kept=%v", clear, eligible, kept)
			}
		})
	}
}
