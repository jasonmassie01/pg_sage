package analyzer

import (
	"time"

	"github.com/pg-sage/sidecar/internal/findingcat"
)

// Coverage states a CoverageAttestor reports.
const (
	CoverageSuccess  = "success"
	CoverageFailed   = "failed"
	CoverageDisabled = "disabled"
)

// Coverage is a producer's latest completed evaluation of its categories,
// for review receipts only: it never resolves a finding.
type Coverage struct {
	// Producer must own every category (findingcat); others are ignored.
	Producer   string
	Categories []string
	// State is CoverageSuccess, CoverageFailed or CoverageDisabled; ""
	// means no evaluation completed yet, and no receipt is written.
	State string
	// At is when the attested evaluation started; zero is the cycle's
	// evidence time.
	At time.Time
	// TTL is how long a success stays current after At. The analyzer
	// never uses less than its own cycle's receipt lifetime, so a
	// continuously running producer stays current between cycles.
	TTL time.Duration
}

// CoverageAttestor is a producer outside the analyzer cycle (such as the
// migration activity poll), or one that evaluates less often than the
// cycle (such as the daily upgrade readiness check), that attests its own
// categories for review receipts. A supplemental detector that implements
// it attests its categories the same way.
type CoverageAttestor interface {
	ReviewCoverage() Coverage
}

// WithCoverageAttestor adds an attestor. It may be called while the
// analyzer runs.
func (a *Analyzer) WithCoverageAttestor(c CoverageAttestor) {
	if c == nil {
		return
	}
	a.attestMu.Lock()
	defer a.attestMu.Unlock()
	a.attestors = append(a.attestors, c)
}

type disabledCoverage Coverage

func (d disabledCoverage) ReviewCoverage() Coverage { return Coverage(d) }

// DisabledCoverage attests that producer is turned off for categories.
func DisabledCoverage(producer string, categories ...string) CoverageAttestor {
	return disabledCoverage{Producer: producer, Categories: categories,
		State: CoverageDisabled}
}

// receiptProducers report every category they own through the cycle
// itself (rules, producerReport). Other producers' categories get a
// receipt only when the cycle marked them or an attestor covers them.
var receiptProducers = []string{findingcat.ProducerAnalyzer, "advisor", "forecaster"}

// ReceiptProducers are the producers whose every category the analyzer
// cycle writes a review receipt for.
func ReceiptProducers() []string { return append([]string(nil), receiptProducers...) }

func isReceiptProducer(producer string) bool {
	for _, p := range receiptProducers {
		if p == producer {
			return true
		}
	}
	return false
}

// attestedCoverage is each attested category's receipt: from the
// supplemental detectors and the attestors, the latter winning.
func (a *Analyzer) attestedCoverage(cycleTTL time.Duration) map[string]receiptRow {
	var sources []CoverageAttestor
	for _, d := range a.detectors {
		if c, ok := d.(CoverageAttestor); ok {
			sources = append(sources, c)
		}
	}
	a.attestMu.Lock()
	sources = append(sources, a.attestors...)
	a.attestMu.Unlock()
	out := map[string]receiptRow{}
	for _, src := range sources {
		cov := src.ReviewCoverage()
		switch cov.State {
		case "":
			continue
		case CoverageSuccess, CoverageFailed, CoverageDisabled:
		default:
			a.logFn("WARN", "analyzer: %s attested review coverage state %q",
				cov.Producer, cov.State)
			continue
		}
		at := cov.At
		if at.IsZero() {
			at = a.eval.collectedAt
		}
		for _, name := range cov.Categories {
			if c, ok := findingcat.Lookup(name); !ok || c.Prefix || c.Producer != cov.Producer {
				a.logFn("WARN", "analyzer: %s cannot attest review coverage of %q",
					cov.Producer, name)
				continue
			}
			out[name] = receiptRow{category: name, state: cov.State, at: at,
				ttl: max(cov.TTL, cycleTTL)}
		}
	}
	return out
}

// SourceCoverage reads completed producer observations without querying
// PostgreSQL. A missing observation remains distinct from a successful poll.
func (a *Analyzer) SourceCoverage() []Coverage {
	if a == nil {
		return nil
	}
	a.attestMu.Lock()
	sources := append([]CoverageAttestor(nil), a.attestors...)
	a.attestMu.Unlock()
	out := make([]Coverage, 0, len(sources))
	for _, src := range sources {
		out = append(out, src.ReviewCoverage())
	}
	return out
}
