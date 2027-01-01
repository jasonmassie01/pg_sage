package analyzer

import (
	"context"
	"testing"
)

// A second caller between Detect and LastEvaluatedCategories can replace the
// latest result. Use an adversarial last result without relying on timing.
type overlappingDetector struct {
	reportingDetector
	mine []string
}

func (d *overlappingDetector) DetectEvaluated(context.Context) ([]Finding, []string, error) {
	return d.findings, d.mine, d.err
}

func TestPG19ReviewSupplementalOwnEvaluation(t *testing.T) {
	for _, mine := range []bool{true, false} {
		a := &Analyzer{logFn: func(string, string, ...any) {}}
		a.eval = newCycleEval()
		d := &overlappingDetector{}
		const category = "upgrade_readiness"
		if mine {
			d.mine = []string{category}
		} else {
			d.evaluated = []string{category}
		}
		a.WithSupplementalDetector(d)
		out := a.runSupplementalDetectors(context.Background())
		if len(out) != 0 || a.eval.resolvable(out)[category] != mine {
			t.Errorf("resolvable=%v, own completed run=%t", a.eval.resolvable(out), mine)
		}
	}
}
