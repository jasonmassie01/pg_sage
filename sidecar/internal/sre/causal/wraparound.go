package causal

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/custodian/freeze"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Wraparound runway / autovacuum starvation: what keeps a table's freeze
// horizon from advancing. A mechanism is supported only while the table
// is near its freeze maximum or the measured runway to the wraparound
// warning limit is short: long transactions and busy autovacuum are
// everyday sights, not incidents.

// Wraparound thresholds (product defaults, AI-SRE-SPEC §4 R2).
const (
	// NearFraction is the share of a table's freeze maximum at which its
	// runway counts as near.
	NearFraction = 0.5
	// WraparoundNearHorizon is the measured runway to the wraparound
	// warning limit that counts as near.
	WraparoundNearHorizon = 14 * 24 * time.Hour
	// pinShare: a holder whose xmin age is at least this share of the
	// table's XID age pins the table; under refuteShare it cannot. The
	// freeze custodian owns the shares, so both decide alike.
	pinShare    = freeze.PinShare
	refuteShare = freeze.RefuteShare
	// An XID rate between samples at least xidSurgeRatio times its trend
	// (and at least xidSurgeFloor per second) is a surge; within
	// xidCalmRatio it is not.
	xidSurgeRatio = 3
	xidCalmRatio  = 1.5
	xidSurgeFloor = 1000
	// minTrendSamples is the fewest samples a trend is read from.
	minTrendSamples = 3
	mechWeight      = 0.3
	nearWeight      = 0.3
	oldestWeight    = 0.1
)

// holderKinds are the xmin-horizon holder kinds each node covers.
var holderKinds = map[NodeID][]string{
	XminHeldBySession:      {probes.HolderSession},
	XminHeldByPreparedXact: {probes.HolderPreparedXact},
	XminHeldByReplication: {probes.HolderSlot, probes.HolderSlotCatalog,
		probes.HolderStandby},
}

// wrapEvidence is what the wraparound family reads.
type wrapEvidence struct {
	xid       walEvidence
	table     *probes.WraparoundTable
	tableEv   string
	age       freezeAge
	holders   []probes.XminHolder
	holdersEv string
	holdersOK bool
	cancels   int64
	cancelEv  string
	cancelOK  bool
	trend     probes.RunwayTrend
	trendOK   bool
	observed  []Fact
	near      bool
	nearFact  Fact
	missing   []Missing
}

// DiagnoseWraparound scores the wraparound runway hypotheses for the
// subject ("table schema.name", "xid" or "mxid"; otherwise the table
// nearest its maximum).
func DiagnoseWraparound(obs []Observation, subject string) Diagnosis {
	w := readWraparound(obs, subject)
	if w.table == nil {
		d := Diagnosis{Family: FamilyWraparound, GraphVersion: GraphVersion,
			Subject: subject, Missing: w.missing,
			Reason: "table freeze horizons unavailable"}
		if name, ok := strings.CutPrefix(subject, "table "); ok && w.tableEv != "" {
			d.Reason = fmt.Sprintf("no usable freeze age for table %s in the sample", name)
		}
		return d
	}
	hs := []Hypothesis{scoreSaturated(w), scoreDisabled(w), scoreCancelled(w)}
	if w.age.kind == probes.RunwayXID {
		hs = append(hs, scoreHolder(w, XminHeldBySession), scoreHolder(w, XminHeldByPreparedXact),
			scoreHolder(w, XminHeldByReplication), scoreXIDSurge(w))
	}
	d := rank(FamilyWraparound, hs)
	d.Missing, d.Observed = w.missing, w.observed
	if d.Subject == "" {
		d.Subject = "table " + w.table.Relation
	}
	if !w.near {
		d.Reason = "this table age is not near its freeze maximum and no measured " +
			"runway to the wraparound warning limit is short"
	} else if !d.Conclusive {
		d.Reason = fmt.Sprintf("Cause unconfirmed. Check vacuum progress and cancellations "+
			"on %s. Verify that its %s age falls.", w.table.Relation, ageName(w.age.kind))
	}
	return d
}

func readWraparound(obs []Observation, subject string) wrapEvidence {
	var w wrapEvidence
	w.xid, w.missing = walSeries(obs, probes.XIDRunwayProbe)
	w.missing = append(w.missing, missingFor(obs, probes.WraparoundTablesProbe,
		probes.AutovacuumCancellations, probes.RunwayTrendsProbe)...)
	if o, ok := find(obs, probes.WraparoundTablesProbe); ok {
		if ts, err := probes.WraparoundTables(o.Result); err == nil {
			w.tableEv = o.EvidenceID
			w.table, w.age = pickTable(ts, subject)
		}
	}
	if w.age.kind == probes.RunwayXID {
		w.missing = append(w.missing, missingFor(obs, probes.XminHorizon)...)
		if o, ok := find(obs, probes.XminHorizon); ok {
			hs, err := probes.XminHolders(o.Result)
			w.holders, w.holdersEv, w.holdersOK = hs, o.EvidenceID, err == nil
		}
	}
	if o, ok := find(obs, probes.AutovacuumCancellations); ok {
		n, err := probes.AutovacuumCancellationCount(o.Result)
		w.cancels, w.cancelEv, w.cancelOK = n, o.EvidenceID, err == nil
	}
	if w.table != nil {
		w.note(w.tableEv, w.age.text(w.table.Relation), w.age.share() >= NearFraction)
		w.readTrend(obs)
	}
	return w
}

type freezeAge struct {
	kind         string
	value, limit float64
}

func (a freezeAge) share() float64 { return a.value / a.limit }

// A table can lead on one age while a different table leads on the other.
func pickTable(ts []probes.WraparoundTable, subject string) (*probes.WraparoundTable, freezeAge) {
	name, byName := strings.CutPrefix(subject, "table ")
	var table *probes.WraparoundTable
	var best freezeAge
	for i := range ts {
		t := &ts[i]
		if byName && t.Relation != name {
			continue
		}
		for _, a := range []freezeAge{{probes.RunwayXID, t.XIDAge, t.FreezeMaxAge},
			{probes.RunwayMXID, t.MXIDAge, t.MXIDFreezeMaxAge}} {
			if (subject == probes.RunwayXID || subject == probes.RunwayMXID) && subject != a.kind {
				continue
			}
			if a.value >= 0 && a.limit > 0 && (table == nil || a.share() > best.share()) {
				table, best = t, a
			}
		}
	}
	return table, best
}

// Only the matching cluster series can supply a warning date.
func (w *wrapEvidence) readTrend(obs []Observation) {
	o, ok := find(obs, probes.RunwayTrendsProbe)
	if !ok || !o.Result.Status.Usable() {
		return
	}
	kind := w.age.kind
	ts, err := probes.RunwayTrends(o.Result)
	tr, found := probes.FindTrend(ts, kind, probes.SubjectCluster)
	if err != nil || !found || tr.Samples < minTrendSamples {
		w.missing = append(w.missing, Missing{ProbeID: probes.RunwayTrendsProbe,
			Reason: kind + "_trend_unavailable"})
		return
	}
	w.trend, w.trendOK = tr, true // Keep consumption for the XID surge comparison.
	basis := "if freezing stops"
	if tr.ValueRatePerS > 0 && !math.IsInf(tr.ValueRatePerS, 0) {
		tr.RatePerS, basis = tr.ValueRatePerS, "at the measured net age growth"
	}
	if s := tr.SecondsToLimit(); !math.IsNaN(s) && !math.IsInf(s, 0) {
		w.note(o.EvidenceID, wrapTrendText(tr, basis, s), s <= WraparoundNearHorizon.Seconds())
	}
}

func (w *wrapEvidence) note(id, text string, near bool) {
	f := Fact{EvidenceID: id, Text: text}
	w.observed = append(w.observed, f)
	if near && !w.near {
		w.near, w.nearFact = true, f
	}
}

func ageName(kind string) string {
	if kind == probes.RunwayMXID {
		return "multixact"
	}
	return "XID"
}

func (a freezeAge) text(table string) string {
	return fmt.Sprintf("table %s has %s age %s, %s times its freeze maximum of %s",
		table, ageName(a.kind), probes.FormatValue(a.value), probes.FormatValue(a.share()),
		probes.FormatValue(a.limit))
}

func wrapTrendText(tr probes.RunwayTrend, basis string, seconds float64) string {
	what := fmt.Sprintf("the cluster's %s age %s", ageName(tr.Kind), probes.FormatValue(tr.LastValue))
	limit := "the wraparound warning limit " + probes.FormatValue(tr.Limit)
	if seconds == 0 {
		return what + " has reached " + limit
	}
	when := "in " + probes.FormatValue(seconds) + " s"
	if date := probes.ProjectedLimit(tr.LastAt, seconds); date != "" {
		when += " (" + date + ")"
	}
	return fmt.Sprintf("%s could reach %s %s %s (%.6g per second, %d samples over %s s)",
		what, limit, when, basis, tr.RatePerS, tr.Samples, probes.FormatValue(tr.SpanS()))
}

// addNear adds the nearness fact to a supported mechanism.
func (w wrapEvidence) addNear(h *Hypothesis) {
	if w.near {
		h.add(nearWeight, w.nearFact.EvidenceID, w.nearFact.Text)
	}
}
