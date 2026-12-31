package runway

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// EvalInput is what one tick evaluates: the measured trends (and where
// their row cap cut them), the current XID reading (nil when unreadable:
// the wraparound trends are then held, not projected) and the current
// tables, slots and sequences, each with whether it could be read.
type EvalInput struct {
	disk            *diskState
	XID             *probes.XIDRunway
	Trends          []probes.RunwayTrend
	TrendsOK        bool
	TrendsTruncated bool
	TrendsLastKind  string // the kind of the last trend a truncated read returned
	Tables          []probes.WraparoundTable
	TablesOK        bool
	Slots           []probes.Slot
	SlotsOK         bool
	// OpenSlots names the slots with an open finding, read only while
	// the slots are unreadable (such a slot may still exist).
	OpenSlots   []string
	Sequences   []probes.SequenceRunway
	SequencesOK bool
	// Capacity is this tick's disk capacity; a disk runway projected
	// against it names its source.
	Capacity DiskCapacity
}

// Runway is one runway that crossed its horizon: the forecast finding it
// opens and the pre-incident investigation it asks for.
type Runway struct {
	Category       string
	ObjectType     string
	Identifier     string
	Kind           sre.TriggerKind
	Subject        string
	Severity       string
	SecondsToLimit float64 // NaN for an overdue table (already past its maximum)
	Title          string
	Recommendation string
	Detail         map[string]any
}

// Evaluate returns the runways that crossed their horizons and the
// categories it could evaluate completely (only those may resolve their
// cleared findings). A category whose trends a truncated read may have
// cut is not evaluated; the runways of the rows returned still open.
func Evaluate(in EvalInput, opts Options) ([]Runway, []string) {
	var out []Runway
	var evaluated []string
	if in.TrendsOK && in.TablesOK && in.trendsComplete(CategoryWraparound) {
		evaluated = append(evaluated, CategoryWraparound)
	}
	if in.TrendsOK && in.trendsComplete(CategoryWAL) {
		evaluated = append(evaluated, CategoryWAL)
	}
	if in.TrendsOK && in.SequencesOK && in.trendsComplete(CategorySequence) {
		evaluated = append(evaluated, CategorySequence)
	}
	if in.disk != nil && in.disk.issue != nil {
		out = append(out, *in.disk.issue)
	}
	if in.TrendsOK {
		for _, tr := range in.Trends {
			if in.disk != nil && tr.Kind == probes.RunwayDiskUsed {
				continue
			}
			if r, ok := trendRunway(tr, in, opts); ok {
				out = append(out, r)
			}
		}
	}
	if in.TablesOK {
		out = append(out, overdueTables(in.Tables, opts)...)
	}
	return out, evaluated
}

// measured reports a trend read from enough samples over enough time.
func measured(tr probes.RunwayTrend, opts Options) bool {
	return tr.Samples >= int64(opts.MinSamples) && tr.SpanS() >= opts.MinSpan.Seconds() &&
		probes.Known(tr.RatePerS) && !math.IsInf(tr.RatePerS, 0) &&
		!math.IsInf(tr.LastValue, 0) && !math.IsInf(tr.Limit, 0)
}

// trendRunway projects one series against its family's horizons.
func trendRunway(tr probes.RunwayTrend, in EvalInput, opts Options) (Runway, bool) {
	if !measured(tr, opts) {
		return Runway{}, false
	}
	var r Runway
	var horizon, critical time.Duration
	switch tr.Kind {
	case probes.RunwayXID, probes.RunwayMXID:
		return ageRunway(tr, in, opts)
	case probes.RunwayDiskUsed, probes.RunwayWALSlot:
		if !(tr.R2 >= levelMinR2) {
			return Runway{}, false
		}
		r = walRunway(tr)
		horizon, critical = opts.DiskHorizon, opts.DiskCritical
	case probes.RunwaySequence:
		return sequenceForecast(tr, in, opts)
	default:
		return Runway{}, false
	}
	if !project(&r, tr, horizon, critical) {
		return Runway{}, false
	}
	r.Detail = trendDetail(tr, horizon)
	source := diskSource(tr, in.Capacity)
	if source != "" {
		r.Detail["capacity_source"] = source
	}
	r.Title, r.Recommendation = storageWords(r, tr, source)
	return r, true
}

func sequenceForecast(tr probes.RunwayTrend, in EvalInput, opts Options) (Runway, bool) {
	sq, found := sequenceOf(in.Sequences, tr.Subject)
	if sq.Cycle {
		return Runway{}, false
	}
	r := Runway{Category: CategorySequence, ObjectType: "sequence",
		Identifier: tr.Subject, Kind: sre.TriggerSequence, Subject: "sequence " + tr.Subject}
	last, edge := sequenceSeries(sq)
	// A direction alone is not a fresh bound. Zero can be an explicit
	// endpoint only on a nonempty range.
	hasRange := found && probes.Known(edge) && (edge != 0 || sq.MaxValue > sq.MinValue)
	if hasRange && probes.Known(sq.Increment) && sq.Increment != 0 &&
		(edge != tr.Limit || last != tr.LastValue) {
		return changedSequence(r, tr, opts.SequenceHorizon)
	}
	r.Detail = trendDetail(tr, opts.SequenceHorizon)
	var date string
	if hasRange && edge > last && edge-last < math.Abs(sq.Increment) {
		r.Detail["seconds_to_limit"] = 0.0
		r.Severity = SeverityCritical
		date = "The next increment exceeds the range. Cached values may remain."
	} else {
		if !project(&r, tr, opts.SequenceHorizon, opts.SequenceCritical) {
			return Runway{}, false
		}
		date = limitDate(r.Detail, "projected_limit_at", "Limit", tr.LastAt, r.SecondsToLimit)
	}
	r.Title, r.Recommendation = sequenceWords(r, tr, sq, hasRange, date)
	return r, true
}

// A previously urgent sample cannot time the current range after a reset or
// bound change. Keep the warning visible without passing on the stale deadline.
func changedSequence(r Runway, tr probes.RunwayTrend, horizon time.Duration) (Runway, bool) {
	if !within(tr.SecondsToLimit(), horizon) {
		return Runway{}, false
	}
	r.SecondsToLimit, r.Severity = math.NaN(), SeverityWarning
	r.Title = "Sequence " + tr.Subject + " changed since the last sample"
	r.Recommendation = "Check the sequence bounds and collect fresh samples to date the limit."
	r.Detail = map[string]any{"runway_kind": tr.Kind, "subject": tr.Subject,
		"projection_unknown": "sequence_changed"}
	return r, true
}

// project sets r's projection and severity when tr reaches its limit
// inside horizon (critical inside critical); false when it does not.
func project(r *Runway, tr probes.RunwayTrend, horizon, critical time.Duration) bool {
	secs := tr.SecondsToLimit()
	if math.IsNaN(secs) || !within(secs, horizon) {
		return false
	}
	r.SecondsToLimit, r.Severity = secs, SeverityWarning
	if within(secs, critical) {
		r.Severity = SeverityCritical
	}
	return true
}

func walRunway(tr probes.RunwayTrend) Runway {
	if tr.Kind == probes.RunwayDiskUsed {
		return Runway{Category: CategoryWAL, ObjectType: "database", Identifier: "disk",
			Kind: sre.TriggerDiskWAL, Subject: "disk"}
	}
	return Runway{Category: CategoryWAL, ObjectType: "replication_slot",
		Identifier: "slot:" + tr.Subject, Kind: sre.TriggerDiskWAL,
		Subject: "slot " + tr.Subject}
}

// sequenceOf returns the sequence name of the current reading.
func sequenceOf(ss []probes.SequenceRunway, name string) (probes.SequenceRunway, bool) {
	for _, s := range ss {
		if s.Sequence == name {
			return s, true
		}
	}
	return probes.SequenceRunway{}, false
}

func trendDetail(tr probes.RunwayTrend, horizon time.Duration) map[string]any {
	return map[string]any{"runway_kind": tr.Kind, "subject": tr.Subject,
		"seconds_to_limit": round2(tr.SecondsToLimit()), "rate_per_s": tr.RatePerS,
		"limit": tr.Limit, "last_value": tr.LastValue, "samples": tr.Samples,
		"span_s": round2(tr.SpanS()), "r2": finiteOrNil(tr.R2),
		"horizon_s": horizon.Seconds()}
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func finiteOrNil(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return round2(v)
}

// diskSource is the capacity source of a disk runway whose limit is this
// tick's capacity; a limit sampled under another capacity names none.
func diskSource(tr probes.RunwayTrend, c DiskCapacity) string {
	if tr.Kind != probes.RunwayDiskUsed || c.Source == "" || tr.Limit != c.Bytes {
		return ""
	}
	return c.Source
}

// limitDate reports an estimate from the last measurement, never from display time.
func limitDate(d map[string]any, field, name string, at time.Time, secs float64) string {
	if secs == 0 {
		return name + " reached at the last measurement."
	}
	due := probes.ProjectedLimit(at, secs)
	if due == "" {
		return name + " date unknown."
	}
	d[field] = due
	return name + " estimated at " + due + "."
}

func storageWords(r Runway, tr probes.RunwayTrend, source string) (string, string) {
	date := limitDate(r.Detail, "projected_limit_at", "Limit", tr.LastAt, r.SecondsToLimit)
	what, limit := "WAL retained by slot "+tr.Subject, "its configured WAL maximum"
	fix := "Check the slot consumer and restore replication progress before WAL is lost."
	if tr.Kind == probes.RunwayDiskUsed {
		what, limit = "Disk usage", "the declared disk capacity"
		if source == CapacityProviderTelemetry {
			limit = "the provider-reported disk capacity"
		}
		fix = "Verify free space on the volume and add capacity before writes stall."
	}
	title := fmt.Sprintf("%s at %.6g of %.6g bytes against %s. %s", what, tr.LastValue,
		tr.Limit, limit, date)
	rec := fmt.Sprintf("%s approaches %s at %.6g bytes per second. %s %s", what, limit,
		tr.RatePerS, date, fix)
	return title, rec
}

func sequenceWords(r Runway, tr probes.RunwayTrend, sq probes.SequenceRunway,
	hasRange bool, date string) (string, string) {
	verb, edge := "grows", "MAXVALUE"
	if sq.Descending() {
		verb, edge = "falls", "MINVALUE"
		r.Detail["limit"], r.Detail["last_value"] = -tr.Limit, -tr.LastValue
		r.Detail["direction"] = "descending"
	}
	next := "Check the current sequence range and column types before widening."
	if _, bound := sequenceSeries(sq); hasRange && bound == tr.Limit {
		r.Detail["binding_limit"] = sq.BindingLimit()
		switch sq.BindingLimit() {
		case probes.LimitColumnType:
			column := sq.OwnerColumn
			if column == "" {
				column = "the narrower column"
			}
			next = "The column limit binds first. Check " + column +
				". Plan to widen referencing columns before the referenced column."
		case probes.LimitExplicitMax:
			// The probe groups explicit bounds under one constant in both directions.
			r.Detail["binding_limit"] = "explicit_" + strings.ToLower(edge)
			next = "The configured " + edge + " binds first. Check column ranges before " +
				"extending that bound. A type change alone may leave the cap in place."
		case probes.LimitSequenceType:
			next = "Check the sequence type limit. Plan wider dependent columns first, " +
				"then widen the sequence or migrate to a larger ID range."
		}
	}
	title := fmt.Sprintf("Sequence %s has a limit of %.0f. %s", tr.Subject, r.Detail["limit"], date)
	rec := fmt.Sprintf("Sequence %s %s by %.6g per day over %d samples. %s %s",
		tr.Subject, verb, tr.RatePerS*86400, tr.Samples, date, next)
	return title, rec
}

// overdueTables are tables this far past their effective freeze maximum.
func overdueTables(ts []probes.WraparoundTable, opts Options) []Runway {
	var out []Runway
	for _, t := range ts {
		f := t.Fraction()
		if !(f >= OverdueRatio) {
			continue
		}
		sev := SeverityWarning
		if f >= OverdueCriticalRatio {
			sev = SeverityCritical
		}
		out = append(out, Runway{Category: CategoryWraparound, ObjectType: "table",
			Identifier: t.Relation, Kind: sre.TriggerWraparound,
			Subject: "table " + t.Relation, Severity: sev, SecondsToLimit: math.NaN(),
			Title: fmt.Sprintf("Table %s is overdue for freezing (%s times its freeze "+
				"maximum)", t.Relation, probes.FormatValue(round2(f))),
			Recommendation: "Autovacuum has not frozen this table past its maximum. A " +
				"read-only pre-incident investigation looks for what holds it back.",
			Detail: map[string]any{"runway_kind": "overdue_table", "relation": t.Relation,
				"xid_age":        finiteOrNil(t.XIDAge),
				"freeze_max_age": finiteOrNil(t.FreezeMaxAge), "mxid_age": finiteOrNil(t.MXIDAge),
				"mxid_freeze_max_age": finiteOrNil(t.MXIDFreezeMaxAge),
				"fraction":            round2(f), "overdue_ratio": OverdueRatio}})
	}
	return out
}

// Finding is the forecast finding a runway opens. It carries no SQL:
// nothing acts on a forecast directly.
func (r Runway) Finding() analyzer.Finding {
	return analyzer.Finding{Category: r.Category, Severity: r.Severity,
		ObjectType: r.ObjectType, ObjectIdentifier: r.Identifier,
		Title: strings.TrimSpace(r.Title), Detail: r.Detail,
		Recommendation: r.Recommendation, ActionRisk: "safe"}
}

// within reports a projection inside a horizon, allowing for the float
// error of a projection computed to land exactly on it.
func within(secs float64, horizon time.Duration) bool {
	return secs <= horizon.Seconds()+1e-6
}
