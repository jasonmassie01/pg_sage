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
		if seq.Limit != 0 {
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

func counterFinding(seq collector.SequenceStats, at time.Time) (Finding, bool) {
	bound, last := seq.Limit, seq.LastValue
	if seq.IncrementBy < 0 {
		// MinInt64 has no positive mirror. Saturate instead of overflowing.
		bound = -max(bound, int64(-math.MaxInt64))
		last = -max(last, int64(-math.MaxInt64))
	}
	// Preserve consumption for counters using a nonzero starting offset.
	start := seq.MinValue
	if seq.IncrementBy < 0 {
		start = -max(seq.MaxValue, int64(-math.MaxInt64))
	}
	if start > 0 && bound > start && last >= start {
		bound -= start
		last -= start
	}
	if bound <= 0 || last < 0 {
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
	return f, ok
}
