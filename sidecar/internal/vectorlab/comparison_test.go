package vectorlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Read the command's wire contract independently of the implementation.
type comparedReport struct {
	Format         int    `json:"format_version"`
	Recommendation string `json:"recommendation"`
	Apply          bool   `json:"auto_apply"`
	Comparison     struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		NextStep string `json:"next_step"`
		Fastest  string `json:"fastest_qualified"`
		Trials   int    `json:"trials"`
		Distinct int    `json:"distinct_queries"`
		Current  struct {
			Qualified bool     `json:"qualified"`
			Recall    float64  `json:"min_recall"`
			P95       float64  `json:"p95_ms"`
			Reasons   []string `json:"reasons"`
			Settings  Variant  `json:"settings"`
			Queries   []struct {
				ID          string   `json:"query_id"`
				Truth       int      `json:"truth_count"`
				Underfilled int      `json:"underfilled_trials"`
				Kinds       []string `json:"plan_kinds"`
				Recall      float64  `json:"min_recall"`
			} `json:"queries"`
		} `json:"current"`
	} `json:"comparison"`
	Variants []struct {
		Qualified bool     `json:"qualified"`
		Reasons   []string `json:"reasons"`
		Diff      struct {
			Reason    string  `json:"reason"`
			Wins      int     `json:"warm_wins"`
			Pairs     int     `json:"warm_pairs"`
			Recovered int     `json:"recovered_trials"`
			Worse     int     `json:"recall_regressions"`
			Savings   float64 `json:"p95_savings_ms"`
		} `json:"comparison"`
	} `json:"variants"`
}

func readCompared(t *testing.T, b []byte) comparedReport {
	t.Helper()
	var out comparedReport
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	c := out.Comparison
	if out.Format != 3 || out.Apply || c.Decision == "" || c.Reason == "" || c.NextStep == "" ||
		len(out.Variants) == 0 || len(c.Current.Queries) == 0 {
		t.Fatalf("missing evidence %s", b)
	}
	for _, key := range []string{"private-row", "hidden-filter", "SECRET", "postgres://",
		`"vector":`, `"filters":`} {
		if strings.Contains(string(b), key) {
			t.Fatalf("private evidence leaked %q", key)
		}
	}
	return out
}

func enablePlanner(m Manifest) (Manifest, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return Manifest{}, err
	}
	return Decode(strings.NewReader(`{"compare_planner":true,` + string(raw[1:])))
}

func plannerManifest(t *testing.T) Manifest {
	t.Helper()
	m := validManifest()
	m.Repeats = 8
	m.FilterColumns = []string{"tenant"}
	for i := range m.Queries {
		m.Queries[i].Filters = []string{"hidden-filter"}
	}
	m, err := enablePlanner(m)
	if err != nil {
		t.Fatalf("cannot request an ordinary planner comparison: %v", err)
	}
	return m
}

type pairedSource struct {
	*fakeSource
	current                   observation
	other                     observation
	plan                      string
	active                    Variant
	before                    func(*pairedSource, int)
	currentErr, errorSettings error
	calls                     []string
	n                         int
}

func plannerPair() *pairedSource {
	s := healthySource()
	return &pairedSource{
		fakeSource: s, plan: "index",
		active:  Variant{EFSearch: 40, IterativeScan: "off"},
		current: observation{rows: s.ann, elapsed: 10 * time.Millisecond},
		other:   observation{rows: s.ann, indexes: s.indexes, elapsed: time.Millisecond},
	}
}

func (s *pairedSource) ordinary(_ context.Context, q Query) (observation, string, error) {
	s.calls = append(s.calls, "current:"+q.ID)
	if s.before != nil {
		s.before(s, s.n)
	}
	s.n++
	return s.current, s.plan, s.currentErr
}

func (s *pairedSource) effective(context.Context) (Variant, error) {
	return s.active, s.errorSettings
}

func (s *pairedSource) observe(ctx context.Context, q Query, v *Variant) (observation, error) {
	if v == nil {
		s.calls = append(s.calls, "truth:"+q.ID)
		return s.fakeSource.observe(ctx, q, nil)
	}
	s.calls = append(s.calls, v.Name+":"+q.ID)
	return s.other, nil
}

func pairedReport(t *testing.T, m Manifest, s *pairedSource) comparedReport {
	t.Helper()
	r, err := runExperiment(t.Context(), s, m)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return readCompared(t, raw)
}

func TestPlannerComparisonPairsAndPrivacy(t *testing.T) {
	m := plannerManifest(t)
	s := plannerPair()
	r := pairedReport(t, m, s)
	c := r.Comparison
	if r.Recommendation != "balanced" || c.Fastest != "balanced" || c.Decision != "try_variant" ||
		c.Trials != 24 || c.Distinct != 3 || !c.Current.Qualified || c.Current.P95 != 10 ||
		c.Current.Recall != 1 || len(c.Current.Queries) != 3 || c.Current.Settings.EFSearch != 40 {
		t.Fatalf("unusable comparison %+v", r)
	}
	d := r.Variants[0].Diff
	if d.Pairs != 21 || d.Wins != 21 || d.Savings != 9 || d.Worse != 0 || d.Reason == "" {
		t.Fatalf("missing paired evidence %+v", d)
	}
	if len(s.calls) != 72 {
		t.Fatalf("measured %d queries instead of 72", len(s.calls))
	}
	for i, q := range m.Queries {
		if !contains(c.Current.Queries[i].Kinds, "index") || c.Current.Queries[i].ID != q.ID {
			t.Fatal("missing query plan attribution")
		}
		for j := range m.Repeats {
			at := 3 * (i*m.Repeats + j)
			got := strings.Join(s.calls[at:at+3], ",")
			expected := "current:" + q.ID + ",truth:" + q.ID + ",balanced:" + q.ID
			if got != expected {
				t.Fatalf("trial %d: %s, want %s", j, got, expected)
			}
		}
	}
}

func TestPlannerComparisonKeepsHealthyCurrentOrWithholds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     func(*pairedSource, *Manifest)
		decision string
	}{
		{"faster", func(s *pairedSource, _ *Manifest) {
			s.other.elapsed = 15 * time.Millisecond
		}, "keep_current"},
		{"tie", func(s *pairedSource, _ *Manifest) {
			s.other.elapsed = s.current.elapsed
		}, "keep_current"},
		{"close", func(s *pairedSource, _ *Manifest) {
			s.other.elapsed = 9001 * time.Microsecond
		}, "keep_current"},
		{"tiny", func(s *pairedSource, _ *Manifest) {
			s.current.elapsed = 90 * time.Microsecond
			s.other.elapsed = time.Microsecond
		}, "keep_current"},
		{"identical", func(s *pairedSource, m *Manifest) {
			s.active = m.Variants[0]
			s.plan = "hnsw"
			s.current.indexes = s.indexes
		}, "keep_current"},
		{"no HNSW", func(s *pairedSource, _ *Manifest) { s.other.indexes = nil }, "keep_current"},
		{"sparse", func(_ *pairedSource, m *Manifest) { m.Repeats = 6 }, "inconclusive"},
		{"one input", func(_ *pairedSource, m *Manifest) {
			for i := range m.Queries {
				m.Queries[i].Vector = m.Queries[0].Vector
			}
		}, "inconclusive"},
		{"uncertain", func(s *pairedSource, _ *Manifest) { s.plan = "unknown" }, "inconclusive"},
		{"empty", func(s *pairedSource, _ *Manifest) {
			s.exact = nil
			s.current.rows = nil
			s.other.rows = nil
		}, "inconclusive"},
		{"both slow", func(_ *pairedSource, m *Manifest) { m.MaxP95MS = .5 }, "inconclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, s := plannerManifest(t), plannerPair()
			tc.edit(s, &m)
			r := pairedReport(t, m, s)
			if r.Recommendation != "" || r.Comparison.Decision != tc.decision {
				t.Fatalf("unjustified change %+v", r)
			}
		})
	}
}

func TestPlannerComparisonRejectsOutlierAndRecallLoss(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.before = func(s *pairedSource, n int) {
		s.current.elapsed = time.Millisecond
		if n%8 == 0 {
			s.current.elapsed = 40 * time.Millisecond
		}
	}
	r := pairedReport(t, m, s)
	if r.Comparison.Decision != "keep_current" || r.Recommendation != "" ||
		r.Variants[0].Diff.Wins != 0 || r.Variants[0].Diff.Savings <= 0 {
		t.Fatalf("cold first passes drove a switch: %+v", r)
	}
	m.MinRecall = .5
	s = plannerPair()
	s.other.rows = []row{{"private-row-1", 1}, {"wrong", 4}}
	r = pairedReport(t, m, s)
	if r.Recommendation != "" || !r.Variants[0].Qualified || r.Variants[0].Diff.Worse != 24 ||
		r.Comparison.Fastest != "balanced" || r.Comparison.Decision != "keep_current" {
		t.Fatalf("fast variant lost quality: %+v", r)
	}
}

func TestPlannerComparisonRepairAndWeakEvidence(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.current.rows = s.ann[:1]
	s.other.elapsed = 30 * time.Millisecond
	r := pairedReport(t, m, s)
	c := r.Comparison
	if c.Decision != "try_variant" || r.Recommendation != "balanced" ||
		c.Current.Qualified || c.Current.Recall != .5 || !contains(c.Current.Reasons, "underfilled") ||
		c.Current.Queries[0].Underfilled != 8 || r.Variants[0].Diff.Recovered != 21 {
		t.Fatalf("quality recovery with a latency cost lost: %+v", r)
	}
	s.n = 0
	s.before = func(s *pairedSource, n int) {
		if n > 0 {
			s.current.rows = s.ann
		}
	}
	r = pairedReport(t, m, s)
	if r.Comparison.Decision != "inconclusive" || r.Recommendation != "" {
		t.Fatalf("one cold miss justified a switch: %+v", r)
	}
}

func TestPlannerComparisonBudgetAndLegacyHash(t *testing.T) {
	m := validManifest()
	m.Queries = make([]Query, 200)
	for i := range m.Queries {
		m.Queries[i] = Query{ID: fmt.Sprint(i), Vector: []float64{float64(i)}}
	}
	m.Repeats = 10
	for i := 1; i <= 2; i++ {
		v := m.Variants[0]
		v.Name = fmt.Sprint(i)
		m.Variants = append(m.Variants, v)
	}
	if _, err := enablePlanner(m); err != nil {
		t.Fatalf("10,000-query boundary: %v", err)
	}
	m.Repeats = 11
	if err := m.Validate(); err != nil {
		t.Fatalf("legacy 8,800-query manifest: %v", err)
	}
	if _, err := enablePlanner(m); err == nil || !strings.Contains(err.Error(), "10000") {
		t.Fatalf("11,000 measured queries accepted: %v", err)
	}
	base := validManifest()
	cmp, err := enablePlanner(base)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := runExperiment(t.Context(), healthySource(), base)
	if err != nil || legacy.FormatVersion != 2 {
		t.Fatalf("legacy report: %+v %v", legacy, err)
	}
	next, err := runExperiment(t.Context(), plannerPair(), cmp)
	if err != nil || legacy.ManifestSHA256 == next.ManifestSHA256 || next.FormatVersion != 3 {
		t.Fatalf("hash did not include comparator metadata: %+v %v", next, err)
	}
}

func TestPlannerComparisonRejectsIncompleteAndMalformedReads(t *testing.T) {
	m := plannerManifest(t)
	for _, edit := range []func(*pairedSource){
		func(s *pairedSource) { s.currentErr = context.DeadlineExceeded },
		func(s *pairedSource) { s.errorSettings = context.Canceled },
		func(s *pairedSource) { s.current.rows = append(s.current.rows, s.exact[2]) },
		func(s *pairedSource) { s.current.rows = []row{{"x", 1}, {"x", 2}} },
		func(s *pairedSource) { s.current.rows = []row{{"x", 2}, {"y", 1}} },
		func(s *pairedSource) { s.current.elapsed = 0 },
		func(s *pairedSource) { s.other.elapsed = -1 },
		func(s *pairedSource) { s.other.rows = s.exact },
	} {
		s := plannerPair()
		edit(s)
		got, err := runExperiment(t.Context(), s, m)
		if err == nil || got.Recommendation != "" || got.FormatVersion != 0 {
			t.Fatalf("malformed trial yielded a report: %+v %v", got, err)
		}
		if s.currentErr != nil && !errors.Is(err, s.currentErr) {
			t.Fatal("lost deadline identity")
		}
		if s.errorSettings != nil && !errors.Is(err, s.errorSettings) {
			t.Fatal("lost cancellation")
		}
	}
	r, err := runExperiment(t.Context(), healthySource(), m)
	if err == nil || r.Recommendation != "" {
		t.Fatal("no ordinary reader became evidence")
	}
}

func TestPlannerComparisonTieAndScarcity(t *testing.T) {
	m, s := plannerManifest(t), plannerPair()
	s.fakeSource = tiedSource()
	s.current.rows, s.other.rows = s.ann, s.ann
	r := pairedReport(t, m, s)
	if r.Comparison.Current.Recall != 1 || !r.Comparison.Current.Qualified ||
		s.tieCalls != 24 || r.Comparison.Decision != "try_variant" {
		t.Fatalf("tie break changed the ordinary denominator: %+v", r)
	}
	s.ties = append(s.ties, row{"one-more", 2})
	r = pairedReport(t, m, s)
	if r.Comparison.Decision != "inconclusive" || r.Recommendation != "" {
		t.Fatalf("possibly capped tie set recommended a change: %+v", r)
	}
	s = plannerPair()
	s.exact, s.current.rows, s.other.rows = s.exact[:1], s.ann[:1], s.ann[:1]
	r = pairedReport(t, m, s)
	if q := r.Comparison.Current.Queries[0]; q.Truth != 1 || q.Recall != 1 || q.Underfilled != 0 {
		t.Fatalf("scarce eligible rows counted as retrieval loss: %+v", q)
	}
}
