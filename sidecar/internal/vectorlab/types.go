// Package vectorlab measures filtered HNSW recall without changing database state.
package vectorlab

import "time"

type Manifest struct {
	Schema             string    `json:"schema"`
	Table              string    `json:"table"`
	IDColumn           string    `json:"id_column"`
	VectorColumn       string    `json:"vector_column"`
	FilterColumns      []string  `json:"filter_columns,omitempty"`
	Distance           string    `json:"distance"`
	K                  int       `json:"k"`
	Repeats            int       `json:"repeats"`
	MinRecall          float64   `json:"min_recall"`
	MaxP95MS           float64   `json:"max_p95_ms"`
	StatementTimeoutMS int       `json:"statement_timeout_ms"`
	TotalTimeoutMS     int       `json:"total_timeout_ms"`
	Variants           []Variant `json:"variants"`
	Queries            []Query   `json:"queries"`
	ComparePlanner     bool      `json:"compare_planner,omitempty"`
}

// Variant is one set of HNSW scan settings. The scan knobs are optional so a
// manifest without them reads, hashes and reports exactly as before.
type Variant struct {
	Name              string   `json:"name"`
	EFSearch          int      `json:"ef_search"`
	IterativeScan     string   `json:"iterative_scan"`
	MaxScanTuples     *int     `json:"max_scan_tuples,omitempty"`
	ScanMemMultiplier *float64 `json:"scan_mem_multiplier,omitempty"`
}

const (
	defaultMaxScanTuples     = 20000
	defaultScanMemMultiplier = 1.0
)

func (v Variant) maxScanTuples() int {
	if v.MaxScanTuples == nil {
		return defaultMaxScanTuples
	}
	return *v.MaxScanTuples
}

func (v Variant) scanMemMultiplier() float64 {
	if v.ScanMemMultiplier == nil {
		return defaultScanMemMultiplier
	}
	return *v.ScanMemMultiplier
}

type Query struct {
	ID      string    `json:"id"`
	Vector  []float64 `json:"vector"`
	Filters []string  `json:"filters,omitempty"`
}

type Report struct {
	FormatVersion   int             `json:"format_version"`
	ManifestSHA256  string          `json:"manifest_sha256"`
	StartedAt       time.Time       `json:"started_at"`
	PostgresVersion string          `json:"postgres_version"`
	VectorVersion   string          `json:"vector_version"`
	Snapshot        string          `json:"snapshot"`
	VectorType      string          `json:"vector_type,omitempty"`
	QueryCount      int             `json:"query_count"`
	Repeats         int             `json:"repeats"`
	ExactP95MS      float64         `json:"exact_p95_ms"`
	Variants        []VariantResult `json:"variants"`
	// AmbiguousBoundaryTies counts queries whose exact top k ends in a
	// distance tie; recall then accepts any of the tied rows.
	AmbiguousBoundaryTies int                `json:"ambiguous_boundary_ties,omitempty"`
	Recommendation        string             `json:"recommendation,omitempty"`
	AutoApply             bool               `json:"auto_apply"`
	Scope                 string             `json:"scope"`
	Comparison            *PlannerComparison `json:"comparison,omitempty"`
}

type VariantResult struct {
	Variant    Variant            `json:"settings"`
	MinRecall  float64            `json:"min_recall"`
	P95MS      float64            `json:"p95_ms"`
	Qualified  bool               `json:"qualified"`
	Reasons    []string           `json:"reasons"`
	Queries    []QueryResult      `json:"queries"`
	Comparison *VariantComparison `json:"comparison,omitempty"`
}

type QueryResult struct {
	QueryID     string   `json:"query_id"`
	MinRecall   float64  `json:"min_recall"`
	Underfilled int      `json:"underfilled_trials"`
	TruthCount  int      `json:"truth_count"`
	Ambiguous   bool     `json:"ambiguous_boundary_tie"`
	IndexNames  []string `json:"hnsw_indexes"`
	PlanKinds   []string `json:"plan_kinds,omitempty"`
}

// PlannerComparison separates variant qualification from the decision to
// change what the application uses. Current does not require an HNSW index.
type PlannerComparison struct {
	Current          VariantResult `json:"current"`
	Trials           int           `json:"trials"`
	DistinctQueries  int           `json:"distinct_queries"`
	FastestQualified string        `json:"fastest_qualified,omitempty"`
	Decision         string        `json:"decision"`
	Reason           string        `json:"reason"`
	NextStep         string        `json:"next_step"`
}

// VariantComparison counts paired trials. P95SavingsMS is positive for
// a faster candidate, negative if quality recovery costs extra latency.
type VariantComparison struct {
	P95SavingsMS      float64 `json:"p95_savings_ms"`
	WarmPairs         int     `json:"warm_pairs"`
	WarmWins          int     `json:"warm_wins"`
	RecoveredTrials   int     `json:"recovered_trials"`
	RecallRegressions int     `json:"recall_regressions"`
	Reason            string  `json:"reason"`
}

type row struct {
	id       string
	distance float64
}

type observation struct {
	rows     []row
	elapsed  time.Duration
	indexes  []string
	planKind string
}
