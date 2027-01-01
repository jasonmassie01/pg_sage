package optimizer

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/sqltoken"
	"github.com/pg-sage/sidecar/internal/verify"
)

type Beneficiary struct {
	QueryID         int64   `json:"queryid"`
	Kind            string  `json:"kind"`
	CallsPerDay     float64 `json:"calls_per_day,omitempty"`
	ObservedCalls   float64 `json:"observed_calls,omitempty"`
	ObservedSavedMs float64 `json:"observed_saved_ms,omitempty"`
	MeanMs          float64 `json:"mean_ms"`
	CostBefore      float64 `json:"cost_before"`
	CostAfter       float64 `json:"cost_after"`
	SavedMsPerDay   float64 `json:"saved_ms_per_day,omitempty"`
}

type Worth struct {
	Roles           map[int64]string `json:"roles,omitempty"`
	MeasuredAt      time.Time        `json:"measured_at"`
	HoursSeen       int              `json:"hours_seen"`
	Basis           string           `json:"basis"`
	Beneficiaries   []Beneficiary    `json:"beneficiaries"`
	SavedMsPerDay   float64          `json:"saved_ms_per_day,omitempty"`
	ObservedSavedMs float64          `json:"observed_saved_ms,omitempty"`
	WriteMsPerDay   float64          `json:"write_ms_per_day"`
	NotPlanned      []int64          `json:"not_planned,omitempty"`
	Columns         []string         `json:"columns"`
	SizeBytes       int64            `json:"size_bytes,omitempty"`
}

type readCost struct {
	id            int64
	before, after float64
}

func scoreReads(queries []QueryInfo, costs []readCost, history verify.Series, hours int) Worth {
	w := Worth{HoursSeen: hours}
	if hours < 1 {
		return w
	}
	byID := map[int64]readCost{}
	for _, c := range costs {
		byID[c.id] = c
	}
	seen := map[int64]bool{}
	for _, q := range queries {
		c, ok := byID[q.QueryID]
		if !ok || c.before <= 0 || c.after < 0 || c.after > c.before*0.90 {
			continue
		}
		gain := min(.95, 1-c.after/c.before)
		if math.IsNaN(gain) || math.IsInf(c.before, 0) {
			continue
		}
		kind := "read"
		if q.Change {
			kind = "change"
		}
		for _, id := range groupIDs(q) {
			if id == 0 || seen[id] {
				continue
			}
			seen[id] = true
			var calls, ms float64
			for _, b := range history[id] {
				calls += float64(b.Calls)
				ms += b.TotalMs
			}
			if calls <= 0 || ms <= 0 || math.IsNaN(ms) || math.IsInf(ms, 0) {
				continue
			}
			w.addBenefit(id, kind, calls, ms, gain, c)
		}
	}
	slices.SortStableFunc(w.Beneficiaries, func(a, b Beneficiary) int {
		return cmp.Compare(b.SavedMsPerDay, a.SavedMsPerDay)
	})
	return w
}

// Preserve the estimate for the actual observations before deriving the
// daily rate. A partial rate is useful only as a projection.
func (w *Worth) addBenefit(id int64, kind string, calls, ms, gain float64, c readCost) {
	hours := float64(w.HoursSeen)
	b := Beneficiary{QueryID: id, Kind: kind, MeanMs: ms / calls,
		CostBefore: c.before, CostAfter: c.after,
		CallsPerDay: calls * 24 / hours, SavedMsPerDay: ms * 24 / hours * gain}
	if w.HoursSeen < 24 {
		b.ObservedCalls, b.ObservedSavedMs = calls, ms*gain
		w.ObservedSavedMs += b.ObservedSavedMs
	}
	w.Beneficiaries = append(w.Beneficiaries, b)
	w.SavedMsPerDay += b.SavedMsPerDay
}

// Partial projections must not appear in a finding or drive prioritization.
func (w *Worth) retainObservedBenefits() {
	w.SavedMsPerDay = 0
	for i := range w.Beneficiaries {
		b := &w.Beneficiaries[i]
		b.CallsPerDay, b.SavedMsPerDay = 0, 0
	}
}

func groupIDs(q QueryInfo) []int64 {
	if len(q.QueryIDs) > 0 {
		return q.QueryIDs
	}
	return []int64{q.QueryID}
}

const unknownWriteCost = "Write cost is unknown until the next complete counter window."

func (w Worth) Rejection() string {
	if w.HoursSeen < 1 {
		return "Less than one complete hour of workload history."
	}
	if len(w.Beneficiaries) == 0 {
		return "No measured statement costs at least 10% less."
	}
	// Admission withholds the daily rate on partial history. A missing
	// rate cannot establish that the daily savings are below the minimum.
	if w.HoursSeen < 24 && (w.SavedMsPerDay == 0 || w.WriteMsPerDay < 0) {
		reason := fmt.Sprintf("Only %d of 24 hours have observations.", w.HoursSeen)
		if w.ObservedSavedMs > 0 {
			reason += fmt.Sprintf(" Estimated savings over those hours are %.0f ms.", w.ObservedSavedMs)
		}
		return reason
	}
	significant := w.SavedMsPerDay >= 60000
	for _, b := range w.Beneficiaries {
		if b.CallsPerDay >= 10 && b.SavedMsPerDay/b.CallsPerDay >= 1000 {
			significant = true
		}
	}
	if !significant {
		return fmt.Sprintf("Saves %.0f s a day, 60 needed.", w.SavedMsPerDay/1000)
	}
	if w.WriteMsPerDay < 0 || math.IsNaN(w.WriteMsPerDay) {
		return unknownWriteCost
	}
	if w.SavedMsPerDay < 2*w.WriteMsPerDay {
		return fmt.Sprintf("Saves %.0f s a day. Extra writes cost about %.0f s a day.",
			w.SavedMsPerDay/1000, w.WriteMsPerDay/1000)
	}
	return ""
}

const usableHoursSQL = `/* pg_sage optimizer */ SELECT c.hour FROM sage.query_rollup_coverage c
 WHERE {db:c} AND c.hour >= $1 AND c.hour < $2 AND c.epoch_breaks=0
   AND c.snapshots > 0 AND c.epoch_source='recorded'
   AND ((c.sampled_queryids > 0 AND c.sampled_exec_ms > 0)
        OR (c.sampled_exec_ms = 0 AND c.db_exec_ms = 0))`

// A query ID can survive an hour with unchanged counters. When sampled
// execution time is zero, only a measured database zero establishes idle.
func (o *Optimizer) history(ctx context.Context, queries []QueryInfo, now time.Time) (
	verify.Series, int, error) {
	end := now.UTC().Truncate(time.Hour)
	start := end.Add(-24 * time.Hour)
	rows, err := histstore.Resolve(o.pool).Query(ctx, usableHoursSQL, start, end)
	if err != nil {
		return nil, 0, fmt.Errorf("read complete hours: %w", err)
	}
	defer rows.Close()
	hours := map[time.Time]bool{}
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			return nil, 0, fmt.Errorf("read covered hour: %w", err)
		}
		hours[at.UTC()] = true
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("scan covered hours: %w", err)
	}
	if len(hours) == 0 {
		return nil, 0, nil
	}
	var ids []int64
	for _, q := range queries {
		ids = append(ids, groupIDs(q)...)
	}
	series, err := verify.NewCounterSource(o.pool).Hourly(ctx, ids, start, end)
	if err != nil {
		return nil, 0, fmt.Errorf("read statement hours: %w", err)
	}
	for id, buckets := range series {
		series[id] = slices.DeleteFunc(buckets, func(b verify.Bucket) bool {
			return !hours[b.Start.UTC()]
		})
	}
	return series, len(hours), nil
}

// ChangedFraction estimates the share of HOT updates that would begin to
// touch an indexed column. Unknown UPDATE shapes count as touching it.
func ChangedFraction(queries []QueryInfo, columns []string) float64 {
	var total, changed float64
	for _, q := range queries {
		scan, err := sqlast.ScanSQL(q.Text)
		if err != nil || scan.Statements != 1 {
			return 1
		}
		ts := sqltoken.Tokenize(q.Text)
		if len(ts) == 0 || ts[0].Text != "update" {
			continue
		}
		calls := float64(max(1, q.Calls))
		total += calls
		if touchesKey(ts, columns) {
			changed += calls
		}
	}
	if total == 0 {
		return 1
	}
	return changed / total
}

func touchesKey(ts []sqltoken.Token, columns []string) bool {
	i := topKeyword(ts, "set") + 1
	if i >= len(ts) {
		return true
	}
	last := min(topKeyword(ts, "from"), topKeyword(ts, "where"), topKeyword(ts, "returning"))
	for i < last {
		if i+1 >= last || !ts[i].Ident || ts[i+1].Text != "=" ||
			slices.Contains(columns, ts[i].Text) {
			return true
		}
		i += 2
		i += topKeyword(ts[i:last], ",") + 1
	}
	return false
}
