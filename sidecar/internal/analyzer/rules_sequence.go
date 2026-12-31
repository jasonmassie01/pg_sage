package analyzer

import (
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/urgency"
)

// SequenceRunwayCategory is the runway finding category that holds a
// sequence's time-to-limit and its owning column's type limit
// (runway.CategorySequence; runway imports this package, so the value is
// pinned by a runway test rather than imported).
const SequenceRunwayCategory = "forecast_sequence_runway"

// Old retained snapshots have only a percentage. Live snapshots also
// give the narrowest reachable column and the direction of travel.
func ruleSequenceExhaustion(
	current *collector.Snapshot,
	_ *collector.Snapshot,
	_ *config.Config,
	_ *RuleExtras,
) []Finding {
	var findings []Finding
	for _, seq := range current.Sequences {
		if seq.Cycle && !seq.Keyed {
			continue
		}
		zeroEdge := (seq.IncrementBy > 0 && seq.MaxValue == 0 && seq.MinValue < 0) ||
			(seq.IncrementBy < 0 && seq.MinValue == 0 && seq.MaxValue > 0)
		if seq.Limit != 0 || zeroEdge {
			f, ok := counterFinding(seq, current.CollectedAt)
			if ok {
				findings = append(findings, f)
			}
			continue
		}
		if seq.PctUsed < 75.0 {
			continue
		}
		findings = append(findings, sequenceExhaustionFinding(seq))
	}
	return findings
}

func sequenceExhaustionFinding(seq collector.SequenceStats) Finding {
	pct := seq.PctUsed
	severity := "warning"
	if pct >= 90.0 {
		severity = "critical"
	}
	ident := seq.SchemaName + "." + seq.SequenceName
	recommendation := fmt.Sprintf("Sequence %s is %.1f%% consumed.", ident, pct)
	if seq.DataType == "integer" || seq.DataType == "smallint" {
		recommendation += " Move to bigint. Widen referencing columns, then the key, then the counter."
	} else {
		recommendation += " Check the configured range and the limits of dependent columns."
	}
	recommendation += fmt.Sprintf(" The time to the limit and the owning column's "+
		"type limit are in the %s finding for this sequence.", SequenceRunwayCategory)
	return Finding{
		Category:         "sequence_exhaustion",
		Severity:         severity,
		ObjectType:       "sequence",
		ObjectIdentifier: ident,
		Title: fmt.Sprintf(
			"Sequence %s is %.1f%% consumed (%s)", ident, pct, seq.DataType,
		),
		Detail: map[string]any{
			"current_value":   seq.LastValue,
			"min_value":       seq.MinValue,
			"max_value":       seq.MaxValue,
			"increment":       seq.IncrementBy,
			"cycle":           seq.Cycle,
			"usage_pct":       pct,
			"data_type":       seq.DataType,
			"runway_category": SequenceRunwayCategory,
		},
		Recommendation: recommendation,
		ActionRisk:     "safe",
	}
}

// counterPosition maps either direction to distance from its starting edge.
// Unsigned subtraction is exact even across zero. Only a span too large for
// the urgency input is scaled, preserving the last remaining value.
func counterPosition(s collector.SequenceStats) (last, bound int64) {
	start, end, current := s.MinValue, s.Limit, s.LastValue
	step := uint64(s.IncrementBy)
	if s.IncrementBy < 0 {
		// Complement reverses signed order without negating MinInt64.
		start, end, current = ^s.MaxValue, ^end, ^current
		step = -step
	}
	if end <= start || current < start {
		return 0, 0
	}
	span := uint64(end) - uint64(start)
	used := uint64(current) - uint64(start)
	if used >= span || span-used < step {
		return 1, 1
	}
	if span > math.MaxInt64 {
		span /= 2
		used = min(used/2, span-1)
	}
	return int64(used), int64(span)
}

func counterFinding(seq collector.SequenceStats, at time.Time) (Finding, bool) {
	last, bound := counterPosition(seq)
	if bound == 0 {
		return Finding{}, false
	}
	// The catalog reports two decimal places. Decide urgency from the full range below.
	seq.PctUsed = math.Round(10000*float64(last)/float64(bound)) / 100
	f := sequenceExhaustionFinding(seq)
	f.Detail["effective_limit"] = seq.Limit
	f.Detail["limit_column"] = seq.Bound
	f.Detail["limit_column_type"] = seq.BoundType
	f.Detail["not_checked"] = "Application code and other systems storing these IDs."
	if seq.Bound != "" {
		f.Recommendation = "Check " + seq.Bound + " (" + seq.BoundType + "). " + f.Recommendation
		if seq.DataType == "bigint" && (seq.BoundType == "integer" || seq.BoundType == "smallint") {
			f.Recommendation += " Widen narrow referencing columns to bigint before the key."
		}
	}
	ok := applyPriority(&f, at, urgency.Counter{Max: bound, Last: last, PerDay: urgency.NotMeasured()})
	if last == bound {
		why := "The next increment exceeds the observed range. Cached IDs may remain."
		f.Detail["why"], f.Recommendation = why, why+" "+f.Recommendation
	}
	return f, ok
}
