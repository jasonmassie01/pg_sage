package vectorlab

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A single above-floor recall loss must disqualify even the fastest setting
// from change advice without corrupting the public qualification ranking.
type tradeoffSource struct{ *pairedSource }

func (s tradeoffSource) observe(ctx context.Context, q Query, v *Variant) (observation, error) {
	o, err := s.pairedSource.observe(ctx, q, v)
	if v != nil {
		if v.Name == "safer" {
			o.elapsed = 4 * time.Millisecond
		} else if s.n == 24 {
			o.rows = []row{{"private-row-1", 1}, {"different", 3}}
		}
	}
	return o, err
}

func TestPlannerHoldoutOneHarmOverridesRank(t *testing.T) {
	m := plannerManifest(t)
	m.MinRecall = .5
	m.Variants = append(m.Variants, Variant{Name: "safer", EFSearch: 120, IterativeScan: "off"})
	r, err := runExperiment(t.Context(), tradeoffSource{plannerPair()}, m)
	if err != nil || r.Comparison == nil || !r.Variants[0].Qualified ||
		r.Comparison.FastestQualified != "balanced" || r.Recommendation != "safer" ||
		r.Comparison.Decision != "try_variant" || r.Variants[0].Comparison.RecallRegressions != 1 ||
		r.Variants[0].Comparison.Reason != "recall_regression" ||
		r.Variants[1].Comparison.Reason != "consistent_speedup" ||
		r.Variants[1].Comparison.WarmWins != 21 {
		t.Fatalf("last query loss masked by aggregate rank: %+v %v", r, err)
	}
}

func runAsReader(t *testing.T, p *pgxpool.Pool, m Manifest, want int, decision string) {
	t.Helper()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			r, err := Run(t.Context(), p, m)
			if err != nil || r.Snapshot == "" || r.Comparison == nil || r.Recommendation != "" ||
				r.Comparison.Decision != decision || r.Comparison.Trials != 24 ||
				r.Comparison.Current.Qualified != (want > 0) || r.Variants[0].Qualified {
				t.Errorf("scope lost: %+v %v", r, err)
				return
			}
			for i, q := range r.Comparison.Current.Queries {
				if q.TruthCount != want || r.Variants[0].Queries[i].TruthCount != want ||
					q.MinRecall != float64(want) || q.Underfilled != 0 {
					t.Errorf("tenant data contaminated a comparison: %+v", q)
				}
			}
			if want == 0 && r.Comparison.Reason != "empty_ground_truth" {
				t.Errorf("missing RLS visibility advice: %+v", r.Comparison)
			}
		})
	}
	wg.Wait()
	if p.Stat().AcquiredConns() != 0 {
		t.Fatal("experiment retained an application connection")
	}
}

func TestPlannerHoldoutRoleChangeAndConcurrentReads(t *testing.T) {
	owner := testPool(t)
	m := shortCatalog(t, owner)
	m.ComparePlanner = true
	p, role := restrictedPool(t, owner)
	if r, err := Run(t.Context(), p, m); err == nil || !strings.Contains(err.Error(), "42501") ||
		r.Recommendation != "" || r.Comparison != nil {
		t.Fatalf("no read permission still produced advice: %+v %v", r, err)
	}
	table := pgx.Identifier{m.Schema, m.Table}.Sanitize()
	for _, sql := range []string{
		"GRANT SELECT ON " + table + " TO " + role,
		"ALTER TABLE " + table + " ENABLE ROW LEVEL SECURITY",
		"CREATE POLICY visible ON " + table + " USING (id <= 1)",
	} {
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	runAsReader(t, p, m, 1, "keep_current")
	_, err := owner.Exec(t.Context(), "ALTER POLICY visible ON "+table+" USING (false)")
	if err != nil {
		t.Fatal(err)
	}
	runAsReader(t, p, m, 0, "inconclusive")
}

func TestPlannerHoldoutScanAttribution(t *testing.T) {
	s := postgresSource{manifest: validManifest(), hnswIndexes: map[string]bool{"ann": true}}
	target := planNode{Schema: "public", RelationName: "vectors", NodeType: "Seq Scan"}
	policy := target
	policy.NodeType, policy.IndexName = "Index Scan", "ann"
	for _, relation := range []string{"InitPlan", "SubPlan"} {
		policy.Relationship = relation
		indexes := make(map[string]bool)
		plan := planNode{NodeType: "Limit", Plans: []planNode{policy, target}}
		if got := s.collectIndexes(plan, indexes); got != "seq_scan" || len(indexes) != 0 {
			t.Fatalf("%s supplied spurious target evidence: scan=%s indexes=%v",
				relation, got, indexes)
		}
	}
	policy.Relationship = ""
	plan := planNode{NodeType: "Append", Plans: []planNode{policy, target}}
	if got := s.collectIndexes(plan, make(map[string]bool)); got != "unknown" {
		t.Fatalf("mixed planner scans credited as %q", got)
	}
}

func TestPlannerHoldoutMaterialityEdges(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	m.Repeats = 5
	m.Queries = append(m.Queries, Query{ID: "d", Vector: []float64{5, 6},
		Filters: []string{"hidden-filter"}})
	s.current.elapsed = time.Millisecond
	s.other.elapsed = 900 * time.Microsecond
	r := pairedReport(t, m, s)
	if r.Comparison.Trials != 20 || r.Comparison.Decision != "try_variant" ||
		r.Variants[0].Diff.Wins != 16 {
		t.Fatalf("inclusive 20-pair, 100 us, 10 percent thresholds lost: %+v", r)
	}
	s.other.elapsed++
	r = pairedReport(t, m, s)
	if r.Recommendation != "" || r.Comparison.Decision != "keep_current" ||
		r.Variants[0].Diff.Wins != 0 {
		t.Fatalf("subthreshold evidence justified a change: %+v", r)
	}
}

func TestPlannerHoldoutRejectsContradictoryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*pairedSource)
	}{
		{"candidate exceeds truth", func(s *pairedSource) {
			s.exact, s.current.rows = s.exact[:1], s.ann[:1]
		}},
		{"current sees an ineligible row", func(s *pairedSource) {
			s.exact, s.other.rows = s.exact[:2], s.ann[:2]
			s.current.rows = []row{{"private-row-1", 1}, {"ineligible", 3}}
		}},
		{"exact scan returns different rows", func(s *pairedSource) {
			s.plan, s.current.rows = "seq_scan", s.ann[:1]
		}},
		{"truth changes between repeats", func(s *pairedSource) {
			s.before = func(s *pairedSource, n int) {
				if n == 1 {
					s.exact[0].id = "newer"
					s.ann[0].id = "newer"
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, s := plannerManifest(t), plannerPair()
			tc.edit(s)
			r := pairedReport(t, m, s)
			if r.Comparison.Decision != "inconclusive" || r.Recommendation != "" {
				t.Fatalf("inconsistent measurements produced advice: %+v", r)
			}
		})
	}
}

func TestPlannerHoldoutRejectsAmbiguousSwitch(t *testing.T) {
	base, err := json.Marshal(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		`"compare_planner":null`,
		`"compare_planner":0`,
		`"compare_planner":"true"`,
		`"compare_planner":true,"compare_planner":false`,
		`"compare_planner":true,"COMPARE_PLANNER":false`,
	} {
		r := strings.NewReader("{" + fragment + "," + string(base[1:]))
		if m, err := Decode(r); err == nil {
			t.Fatalf("ambiguous switch %q decoded with planner=%t", fragment, m.ComparePlanner)
		}
	}
}

func TestPlannerRetestExistingAppRoleSettings(t *testing.T) {
	owner := testPool(t)
	m := seedVectors(t, owner)
	m.ComparePlanner, m.Repeats = true, 7
	cfg := owner.Config().Copy()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET hnsw.ef_search=100; SET hnsw.iterative_scan=strict_order")
		return err
	}
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := Run(t.Context(), p, m)
	if err != nil || r.Comparison == nil {
		t.Fatalf("comparison missing: %+v %v", r, err)
	}
	c := r.Comparison
	if c.Trials != 21 || c.Decision != "keep_current" || c.FastestQualified != "balanced" ||
		r.Recommendation != "" || r.Variants[0].Comparison.Reason != "already_configured" ||
		c.Current.Variant.EFSearch != 100 || c.Current.Variant.IterativeScan != "strict_order" ||
		!c.Current.Qualified {
		t.Fatalf("recommended active HNSW settings: %+v %#v", c, r.Variants)
	}
	for _, q := range c.Current.Queries {
		if len(q.PlanKinds) != 1 || q.PlanKinds[0] != "hnsw" || len(q.IndexNames) != 1 {
			t.Fatalf("lost index attribution between trials: %+v", q)
		}
	}
	t.Logf("existing HNSW kept, ordinary %.4f ms vs named %.4f ms on %d pairs",
		c.Current.P95MS, r.Variants[0].P95MS, c.Trials)
}

func TestPlannerRetestInertAndUnknownControls(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	m.Variants[0] = Variant{Name: "unchanged", EFSearch: 40, IterativeScan: "off",
		MaxScanTuples: intPtr(30000)}
	s.plan, s.current.indexes = "hnsw", s.indexes
	r := pairedReport(t, m, s)
	if r.Recommendation != "" || r.Comparison.Decision != "keep_current" ||
		r.Variants[0].Diff.Reason != "already_configured" {
		t.Fatalf("changing inactive iterative limits was recommended: %+v", r)
	}
	s.active.IterativeScan = ""
	got, err := runExperiment(t.Context(), s, m)
	if err == nil || !strings.Contains(err.Error(), "current pgvector search controls") ||
		got.Comparison != nil || got.Recommendation != "" {
		t.Fatalf("unreadable session knobs produced a report: %+v %v", got, err)
	}
}

func TestPlannerRetestWarmWinEdge(t *testing.T) {
	for _, wins := range []int{13, 14} {
		m, s := plannerManifest(t), plannerPair()
		s.before = func(s *pairedSource, n int) {
			s.current.elapsed, s.other.elapsed = 10*time.Millisecond, time.Millisecond
			warm := n - n/m.Repeats
			if n%m.Repeats > 0 && warm > wins {
				s.current.elapsed, s.other.elapsed = 5*time.Millisecond, 5*time.Millisecond
			}
		}
		r := pairedReport(t, m, s)
		if r.Variants[0].Diff.Wins != wins || r.Variants[0].Diff.Pairs != 21 ||
			(r.Recommendation != "") != (wins == 14) {
			t.Fatalf("%d of 21 warm pairs misclassified: %+v", wins, r)
		}
	}
}

func TestPlannerRetestVisibleSetShrinks(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.before = func(s *pairedSource, n int) {
		if n == 23 {
			s.exact, s.current.rows = s.exact[:1], s.ann[:1]
		}
	}
	r := pairedReport(t, m, s)
	if r.Recommendation != "" || r.Comparison.Reason != "unstable_truth" ||
		r.Comparison.Decision != "inconclusive" {
		t.Fatalf("final change in visibility did not withhold advice: %+v", r)
	}
}

func TestPlannerAuditWeakAndInertEvidence(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.plan = "hnsw"
	r := pairedReport(t, m, s)
	if r.Comparison.Reason != "unverified_plan" || r.Comparison.Decision != "inconclusive" ||
		r.Recommendation != "" {
		t.Fatalf("unattributed HNSW plan treated as proof: %+v", r)
	}
	s.current.indexes = s.indexes
	s.exact = append(s.exact, row{"impossible-extra", 4})
	r = pairedReport(t, m, s)
	if r.Comparison.Reason != "unstable_truth" || r.Recommendation != "" {
		t.Fatalf("an overlong exact read justified a recommendation: %+v", r)
	}
	s = plannerPair()
	limit := 5.0
	m.Variants[0] = s.active
	m.Variants[0].Name, m.Variants[0].ScanMemMultiplier = "unused", &limit
	r = pairedReport(t, m, s)
	if r.Comparison.Decision != "keep_current" || r.Recommendation != "" ||
		r.Variants[0].Diff.Reason != "already_configured" {
		t.Fatalf("inactive memory multiplier produced advice: %+v", r)
	}
}

func TestPlannerAuditRelaxedOrderingAndPlanPaths(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.plan, s.current.indexes = "hnsw", s.indexes
	s.current.rows = []row{s.ann[1], s.ann[0]}
	s.active.IterativeScan = "relaxed_order"
	r := pairedReport(t, m, s)
	if r.Comparison.Current.Recall != 1 || !r.Comparison.Current.Qualified ||
		r.Recommendation != "balanced" || s.current.rows[0].distance != 2 {
		t.Fatalf("relaxed settings or source rows lost: %+v", r)
	}
	source := postgresSource{manifest: m}
	for node, want := range map[string]string{
		"Index Only Scan": "index", "Index Scan": "index", "Bitmap Heap Scan": "bitmap",
	} {
		plan := planNode{NodeType: node, Schema: m.Schema, RelationName: m.Table}
		names := make(map[string]bool)
		if got := source.collectIndexes(plan, names); got != want || len(names) != 0 {
			t.Fatalf("path %q attributed as %q with %v", node, got, names)
		}
	}
}
