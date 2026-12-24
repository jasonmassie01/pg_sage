package modelpass

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// The regression reader selects one query and excludes resets and missing
// counter pairs in SQL. review_hourly groups all sampled queries by hour.
// Keep those observations separate even when both are cited in one report.
type callReader struct {
	Profile, Scope, Topic, View, Source string
	Observed                            time.Time `json:"observed_at"`
	Values                              struct {
		End  time.Time  `json:"end_utc"`
		Pair []callHour `json:"completed_pair"`
	}
	Start, End    time.Time
	Hours         int   `json:"requested_hours"`
	ObservedHours int   `json:"observed_hours"`
	Missing       []int `json:"missing_hours_ago"`
	Excluded      *int  `json:"excluded_rows"`
	Resets        *int  `json:"reset_rows"`
	Rows          []callHour
}

type callHour struct {
	Start time.Time `json:"start_utc"`
	Hour  time.Time
	Ago   *int `json:"hours_ago"`
	Calls int64
	Exec  json.RawMessage `json:"exec_ms"`
	Mean  json.RawMessage `json:"mean_ms"`
}

type callMeans struct {
	prior, recent float64
	end           time.Time
}

// Require one complete cited measurement. Partial projections never combine
// to make a pair, and two matching readers may not contradict each other.
func (c *checker) citedMeans(cited []agentloop.Evidence, workload bool) (callMeans, bool) {
	var pair callMeans
	for _, e := range cited {
		if !strings.HasPrefix(e.ID, "review/") {
			continue
		}
		var r callReader
		if json.Unmarshal([]byte(e.Text), &r) != nil {
			return callMeans{}, false
		}
		if workload && r.View != "review_hourly" || !workload && r.Topic != "regression" {
			continue
		}
		if r.Profile != "review_telemetry_v1" || r.Scope != "current database" {
			return callMeans{}, false
		}
		var next callMeans
		var ok bool
		switch kind := c.receiptKind(e); {
		case kind == "history" && workload:
			next, ok = r.workloadMeans()
		case kind == "probe" && !workload:
			next, ok = r.queryMeans()
		}
		if !ok || next.prior <= 0 || !pair.end.IsZero() && pair != next {
			return callMeans{}, false
		}
		pair = next
	}
	return pair, !pair.end.IsZero()
}

func (r *callReader) queryMeans() (callMeans, bool) {
	end, rows := r.Values.End, r.Values.Pair
	if len(rows) != 2 || !utcHour(end) || r.Observed.Before(end) ||
		!rows[0].Start.Equal(end.Add(-2*time.Hour)) ||
		!rows[1].Start.Equal(end.Add(-time.Hour)) {
		return callMeans{}, false
	}
	prior, ok := rows[0].mean(true)
	recent, valid := rows[1].mean(true)
	return callMeans{prior, recent, end.UTC()}, ok && valid
}

func utcHour(t time.Time) bool {
	return !t.IsZero() && t.Equal(t.Truncate(time.Hour))
}

func (r *callReader) completeHours() bool {
	if r.Source != "sage.query_rollup_hourly" || r.Excluded == nil || *r.Excluded != 0 ||
		r.Resets == nil || *r.Resets != 0 || r.Hours < 2 || r.Hours > 24 ||
		!utcHour(r.End) || r.End.Sub(r.Start) != time.Duration(r.Hours)*time.Hour ||
		r.ObservedHours < 2 || r.Missing == nil || r.ObservedHours+len(r.Missing) != r.Hours {
		return false
	}
	// The reader reports missing hours in ascending order. Older gaps
	// cannot invalidate two present adjacent hours at the end of the window.
	last := 2
	for _, n := range r.Missing {
		if n <= last || n > r.Hours {
			return false
		}
		last = n
	}
	return true
}

func (r *callReader) workloadMeans() (callMeans, bool) {
	if !r.completeHours() {
		return callMeans{}, false
	}
	var found [3]bool
	var means [3]float64
	for _, row := range r.Rows {
		n := row.hoursAgo(r.End)
		if n < 1 || n > r.Hours {
			return callMeans{}, false
		}
		if n > 2 {
			continue
		}
		if found[n] {
			return callMeans{}, false
		}
		means[n], found[n] = row.mean(false)
		if !found[n] {
			return callMeans{}, false
		}
	}
	return callMeans{means[2], means[1], r.End.UTC()}, found[1] && found[2]
}

func (h callHour) hoursAgo(end time.Time) int {
	if !h.Hour.IsZero() {
		n := int(end.Sub(h.Hour) / time.Hour)
		if !utcHour(h.Hour) || h.Ago != nil && *h.Ago != n {
			return 0
		}
		return n
	}
	if h.Ago == nil {
		return 0
	}
	return *h.Ago
}

// Queries always supply the raw total and mean. A workload projection may
// select either. Missing and explicit null have different meanings.
func (h callHour) mean(query bool) (float64, bool) {
	if h.Calls < 10 || query && (h.Exec == nil || h.Mean == nil) {
		return 0, false
	}
	var mean, exec *float64
	if h.Mean != nil && (json.Unmarshal(h.Mean, &mean) != nil || mean == nil || *mean < 0) {
		return 0, false
	}
	if h.Exec == nil {
		if mean == nil {
			return 0, false
		}
		return *mean, true
	}
	if json.Unmarshal(h.Exec, &exec) != nil || exec == nil || *exec < 0 {
		return 0, false
	}
	derived := *exec / float64(h.Calls)
	// Allow a final rounding bit in the reported mean. Always use the
	// original operands for comparisons, including the twofold cutoff.
	if mean != nil && *mean != derived && math.Nextafter(*mean, derived) != derived {
		return 0, false
	}
	return derived, true
}
