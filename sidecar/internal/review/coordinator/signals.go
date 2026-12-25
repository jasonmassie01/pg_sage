package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

// Signal describes one measured observation and an alternative. It is
// never an executable instruction or proof of causality.
type Signal struct {
	Current     *VacuumCheck       `json:"current,omitempty"`
	Topic       string             `json:"topic"`
	State       string             `json:"state"`
	Evidence    string             `json:"evidence,omitempty"`
	Source      string             `json:"source"`
	Values      map[string]float64 `json:"values"`
	Formula     string             `json:"formula"`
	Alternative string             `json:"alternative"`
	Next        string             `json:"next"`
}

type Contrast struct {
	Plan        string `json:"plan"`
	PriorRows   int64  `json:"prior_rows"`
	RecentRows  int64  `json:"recent_rows"`
	PriorTemp   int64  `json:"prior_temp_blocks_written"`
	RecentTemp  int64  `json:"recent_temp_blocks_written"`
	PriorReads  int64  `json:"prior_shared_reads"`
	RecentReads int64  `json:"recent_shared_reads"`
}

func (e *episode) diagnose(ctx context.Context, p *workpack.Pack) error {
	start := time.Now()
	var ix workpack.Indexes
	var av workpack.Autovacuum
	for _, section := range []struct {
		name, phase string
		dst         any
	}{
		{"indexes.json", "index_retirement", &ix}, {"autovacuum.json", "vacuum_debt", &av},
	} {
		e.Phase = section.phase
		if b := p.File(section.name); b != nil {
			if err := json.Unmarshal(b, section.dst); err != nil {
				return fmt.Errorf("inspect %s: %w", section.name, err)
			}
		}
	}
	vacuum := vacuumSignal(av)
	if err := e.checkVacuum(ctx, p, av, &vacuum); err != nil {
		return err
	}
	for _, s := range []Signal{indexSignal(ix, p.Window), vacuum} {
		e.Phase = s.Topic
		state := "done"
		if s.State == "unknown" {
			state = "partial"
		}
		if err := e.stage(ctx, start, s.Topic, state, s.State, s); err != nil {
			return err
		}
	}
	return nil
}

func indexSignal(ix workpack.Indexes, w workpack.Window) Signal {
	s := Signal{Topic: "index_retirement", Source: "indexes.json", State: "unknown",
		Values:      map[string]float64{"observed_indexes": float64(len(ix.Indexes))},
		Formula:     "Index scan delta over the measured window, per unchanged index OID and epoch.",
		Alternative: "Reporting replicas or rare jobs can use an index idle on this server.",
		Next:        "Check replica reads, scheduled jobs and failover history before retirement."}
	days := int(w.To.Sub(w.From) / (24 * time.Hour))
	s.Values["requested_days"] = float64(days)
	for _, f := range ix.Indexes {
		state := indexState(f, w, days, ix.ScansStatus)
		s.Values[state]++
		if state == "locally_idle" && s.Evidence == "" {
			s.Evidence = f.ID
			s.Values["example_observed_hours"] = f.History.Last.Sub(f.History.First).Hours()
			s.Values["example_largest_gap_seconds"] = float64(f.History.MaxGapSeconds)
		}
	}
	if ix.Truncated {
		s.Values["truncated"] = 1
	}
	switch {
	case s.Values["locally_idle"] > 0:
		s.State = "needs_replica_evidence"
	case s.Values["unknown"] > 0 || ix.Truncated:
		s.Next = "Collect continuous snapshots across one complete workload cycle. Verify reset epochs."
	case s.Values["used"] > 0:
		s.State = "used"
	case s.Values["protected"] > 0:
		s.State = "protected"
	}
	return s
}

func indexState(f workpack.IndexFact, w workpack.Window, days int, status string) string {
	if f.Primary || f.Unique || f.ConstraintBacking || !f.Valid {
		return "protected"
	}
	n, ok := f.Scans.(float64)
	if v, yes := f.Scans.(int); yes {
		n, ok = float64(v), true
	}
	if v, yes := f.Scans.(int64); yes {
		n, ok = float64(v), true
	}
	if !ok || n < 0 || math.IsInf(n, 0) || math.Trunc(n) != n || status != "ok" {
		return "unknown"
	}
	if n > 0 {
		return "used"
	}
	h := f.History
	if !h.Covers(days) || h.First.Before(w.From) || h.Last.After(w.To) ||
		h.Last.Sub(h.First) < w.To.Sub(w.From)-time.Hour {
		return "unknown"
	}
	return "locally_idle"
}

func vacuumSignal(av workpack.Autovacuum) Signal {
	s := Signal{Topic: "vacuum_debt", Source: "autovacuum.json", State: "unknown",
		Values:      map[string]float64{"observed_tables": float64(len(av.Tables))},
		Formula:     "Last minus first estimated dead rows over three consecutive UTC dates.",
		Alternative: "A batch update or a long transaction can mimic a slow vacuum worker.",
		Next:        "Compare effective thresholds, active vacuum progress and old transaction ages."}
	for _, t := range av.Tables {
		a, b, c, ok := recentDeadRows(t, av.Days)
		if !ok {
			s.Values["incomplete_tables"]++
			continue
		}
		if a >= b || b >= c {
			s.Values["not_rising_tables"]++
			continue
		}
		s.Values["rising_tables"]++
		if s.Values["increase_rows"] >= float64(c-a) {
			continue
		}
		s.State = "rising"
		s.Evidence = t.ID
		s.Values["first_dead_rows"] = float64(a)
		s.Values["middle_dead_rows"] = float64(b)
		s.Values["last_dead_rows"] = float64(c)
		s.Values["increase_rows"] = float64(c - a)
	}
	if av.Truncated {
		s.Values["truncated"] = 1
	}
	if s.State == "unknown" && s.Values["incomplete_tables"] == 0 &&
		s.Values["not_rising_tables"] > 0 && !av.Truncated {
		s.State = "not_rising"
	}
	if s.State == "unknown" {
		s.Next = "Collect three consecutive days for the same table identity."
	}
	return s
}

func recentDeadRows(t workpack.AutovacuumFact, days []string) (int64, int64, int64, bool) {
	n := len(days)
	h := t.History
	if n < 3 || len(t.DeadTuples) != n || h == nil || h.OID == 0 || h.Last.Before(h.First) {
		return 0, 0, 0, false
	}
	var vals [3]int64
	var prior time.Time
	for k, date := range days[n-3:] {
		d, err := time.Parse(time.DateOnly, date)
		value := t.DeadTuples[n-3+k]
		if err != nil || value == nil || *value < 0 || d.Before(h.First.UTC().Truncate(24*time.Hour)) ||
			d.After(h.Last) || k > 0 && d.Sub(prior) != 24*time.Hour {
			return 0, 0, 0, false
		}
		prior = d
		vals[k] = *value
	}
	return vals[0], vals[1], vals[2], true
}
