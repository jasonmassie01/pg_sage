package autovacuum

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// plan is the arithmetic's result for one table.
type plan struct {
	peak, target, growth, lag, budget float64
	scale, thresh, analyze            float64
	positive                          int
	keys                              []string // the keys the step sets, in order
}

// judge is one table's candidate, if any; a table it cannot judge is
// noted in the coverage with why.
func judge(f workpack.AutovacuumFact, g globals, cov *candidate.Coverage,
) (candidate.Candidate, bool) {
	t, why := readTable(f, g)
	if why != "ok" {
		if why != "" {
			cov.Note("%s left alone: %s", f.Table, why)
		}
		return candidate.Candidate{}, false
	}
	rise, positive := medianRise(t.dead)
	p := plan{peak: maxOf(t.dead), target: math.Floor(TargetDeadShare * t.live),
		growth: rise / 24, positive: positive, lag: g.naptimeHours + MarginHours}
	if p.peak <= p.target {
		return candidate.Candidate{}, false
	}
	if positive == 0 {
		cov.Note("%s left alone: no measured daily rise for a trigger forecast", f.Table)
		return candidate.Candidate{}, false
	}
	p.budget = p.target - p.growth*p.lag
	c := base(t, g, p)
	if p.budget < 1 || !p.size(t) {
		return fallingBehind(c, t, p), true
	}
	if why := p.render(&c, t); why != "" {
		cov.Note("%s left alone: %s", f.Table, why)
		return candidate.Candidate{}, false
	}
	return c, true
}

// size computes the new trigger. The threshold drops to at most a tenth of
// the budget, only together with keys of the same prior state (one
// statement must roll back exactly); the scale factor takes the rest of
// the budget, floored to 0.001. false when it would not tighten the
// trigger, or the tightest trigger it may set still predicts a peak over
// the target (a threshold it cannot lower, or the 0.001 floor): no step
// may claim a peak it cannot hold.
func (p *plan) size(t table) bool {
	set := func(k string) bool { _, ok := t.fact.Reloptions[k]; return ok }
	p.keys, p.thresh = []string{keyScale}, t.thresh
	if want := math.Min(t.thresh, math.Floor(p.budget*thresholdShare)); want != t.thresh &&
		set(keyThresh) == set(keyScale) {
		p.keys, p.thresh = append(p.keys, keyThresh), want
	}
	p.scale = math.Max(0.001, math.Floor((p.budget-p.thresh)/t.live*1000)/1000)
	if p.scale >= t.scale || p.predicted(t) > p.target {
		return false
	}
	p.analyze = math.Max(0.001, math.Floor(p.scale/2*1000)/1000)
	if p.analyze < t.anal && set(keyAnalyze) == set(keyScale) {
		p.keys = append(p.keys, keyAnalyze)
	}
	return true
}

// render writes the step's SQL, rollback and prediction; why is set when
// a value falls outside pgconf's range (never emitted raw).
func (p plan) render(c *candidate.Candidate, t table) string {
	values := map[string]string{keyScale: num(p.scale), keyThresh: num(p.thresh),
		keyAnalyze: num(p.analyze)}
	var set, prior, reset []string
	for _, k := range p.keys {
		if ok, why := pgconf.ValidateReloption(k, values[k]); !ok {
			return why
		}
		set = append(set, k+" = "+values[k])
		if v, ok := t.fact.Reloptions[k]; ok {
			prior = append(prior, k+" = "+literal(v))
		} else {
			reset = append(reset, k)
		}
	}
	rel := sanitize.QuoteQualifiedName(t.schema, t.name)
	c.ActionType, c.Reversible = "set_table_autovacuum", true
	c.Approval = candidate.ApprovalAutomatic
	c.ForwardSQL = "ALTER TABLE " + rel + " SET (" + strings.Join(set, ", ") + ")"
	c.RollbackSQL = "ALTER TABLE " + rel + " RESET (" + strings.Join(reset, ", ") + ")"
	if len(prior) > 0 {
		c.RollbackSQL = "ALTER TABLE " + rel + " SET (" + strings.Join(prior, ", ") + ")"
	}
	predicted := p.predicted(t)
	pct := (p.peak - predicted) / p.peak * 100
	c.Prediction.SizePct = &pct
	c.Prediction.Quantities["predicted_peak"] = predicted
	c.Reason = fmt.Sprintf("The highest estimated dead row count on %s was %.0f "+
		"(%.1f%% of %.0f live rows). The median positive daily change across %d rises "+
		"averages %.0f per hour. With %s and an assumed %.3f hour delay, "+
		"the trigger plus estimated growth gives a peak near %.0f (target %.0f%%). "+
		"Check vacuum duration, worker availability and write bursts before changing settings.",
		t.fact.Table, p.peak, p.peak/t.live*100, t.live,
		p.positive, p.growth, strings.Join(set, ", "),
		p.lag, predicted, TargetDeadShare*100)
	c.ID = candidate.NewID(c.Generator, c.Kind, c.Target, c.IDBody())
	return ""
}

// predicted is the dead-tuple peak under the planned trigger: the trigger
// plus the growth while autovacuum gets to the table.
func (p plan) predicted(t table) float64 {
	return p.thresh + p.scale*t.live + p.growth*p.lag
}

// base is the candidate's common part: what it cites and the numbers.
func base(t table, g globals, p plan) candidate.Candidate {
	return candidate.Candidate{Generator: Name, Dimension: Dimension, Kind: KindTable,
		Target: t.fact.Table, EvidenceIDs: append([]string{t.fact.ID}, g.ids...),
		Prediction: candidate.Prediction{Metric: MetricDeadPeak, Direction: "down",
			Tier: candidate.TierNone, Source: "arithmetic: dead-tuple growth fitted over " +
				"the window's daily snapshots",
			Quantities: map[string]float64{"live_tuples": t.live, "dead_tuple_peak": p.peak,
				"target_dead": p.target, "growth_per_hour": p.growth, "lag_hours": p.lag,
				"observed_days": float64(len(t.dead)), "positive_intervals": float64(p.positive)}}}
}

// fallingBehind is advice: no trigger holds the target, because the dead
// tuples grow faster than autovacuum clears them or the trigger is already
// tighter than the arithmetic asks.
func fallingBehind(c candidate.Candidate, t table, p plan) candidate.Candidate {
	c.Kind, c.ActionType = KindFallingBehind, candidate.ActionAdvice
	c.Reason = fmt.Sprintf("Autovacuum may be falling behind on %s. Estimated dead rows "+
		"reached %.0f (target %.0f). The median positive daily change implies %.0f per hour. "+
		"The estimate does not support a tighter trigger (scale factor now %s, "+
		"threshold now %s). Check vacuum duration, worker availability, cost limits "+
		"and long-running transactions.", t.fact.Table, p.peak, p.target, p.growth,
		num(t.scale), num(t.thresh))
	c.ID = candidate.NewID(c.Generator, c.Kind, c.Target, c.IDBody())
	return c
}

// medianRise reports positive net changes only. A decline alone cannot
// establish that vacuum ran or quantify the total number of dead tuples created.
func medianRise(dead []float64) (float64, int) {
	var rises []float64
	for i := 1; i < len(dead); i++ {
		if d := dead[i] - dead[i-1]; d > 0 {
			rises = append(rises, d)
		}
	}
	if len(rises) == 0 {
		return 0, 0
	}
	sort.Float64s(rises)
	m := len(rises) / 2
	if len(rises)%2 == 0 {
		return (rises[m-1] + rises[m]) / 2, len(rises)
	}
	return rises[m], len(rises)
}

func maxOf(xs []float64) float64 {
	m := xs[0]
	for _, x := range xs[1:] {
		m = math.Max(m, x)
	}
	return m
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// literal renders a stored reloption value: bare when it is a plain
// number, quoted otherwise (PostgreSQL then stores it as written).
func literal(v string) string {
	if _, err := strconv.ParseFloat(v, 64); err == nil && !strings.ContainsAny(v, " +-eE") {
		return v
	}
	return sanitize.QuoteLiteral(v)
}
