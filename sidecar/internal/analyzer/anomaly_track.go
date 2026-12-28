package analyzer

import (
	"context"
	"time"
)

// anomalyState is one series' run of anomalous and normal cycles.
type anomalyState struct {
	streak  int // consecutive anomalous cycles
	calm    int // consecutive normal cycles since the finding opened
	open    bool
	episode time.Time // the first anomalous cycle of the episode
}

// anomalyTracker remembers, per finding identity, the cycles that open
// and resolve a workload_anomaly: two consecutive anomalous cycles open
// it, two consecutive normal ones resolve it. Only touched by the cycle
// goroutine. Open wait episodes are restored without assuming any calm.
type anomalyTracker map[string]*anomalyState

// Anomaly hysteresis: cycles to open and to resolve a finding.
const (
	anomalyOpenCycles    = 2
	anomalyResolveCycles = 2
)

// judged records a cycle with a verdict on ident. emit reports that the
// finding is (still) open with the given episode; keep that an open
// finding is kept open: on its first normal cycle, and on an anomalous
// cycle that does not open one yet (after a restart the tracker is empty
// while sage.findings still holds the open finding).
func (t anomalyTracker) judged(ident string, anomalous bool,
	at time.Time) (emit, keep bool, episode time.Time) {
	st := t[ident]
	if !anomalous {
		if st == nil || !st.open {
			delete(t, ident)
			return false, false, time.Time{}
		}
		st.streak, st.calm = 0, st.calm+1
		if st.calm < anomalyResolveCycles {
			return false, true, time.Time{}
		}
		delete(t, ident)
		return false, false, time.Time{}
	}
	if st == nil {
		st = &anomalyState{episode: at}
		t[ident] = st
	}
	st.streak, st.calm = st.streak+1, 0
	if st.open || st.streak >= anomalyOpenCycles {
		st.open = true
		return true, false, st.episode
	}
	return false, true, time.Time{}
}

// unjudged records a cycle without a verdict on ident (a learning bucket,
// an idle statement): an open finding is kept, a run in progress ends.
func (t anomalyTracker) unjudged(ident string) (keep bool) {
	st := t[ident]
	if st != nil && st.open {
		st.calm, st.streak = 0, 0
		return true
	}
	delete(t, ident)
	return false
}

// An unread cycle interrupts the run of consecutive normal observations.
func (t anomalyTracker) interruptWaitRuns() {
	for _, class := range waitClasses {
		t.unjudged(MetricWaitSessions + ":" + class)
	}
}

// Restore just the bounded set of wait identities. Starting from an open
// row, require two new normal observations even if the old process had one.
func (a *Analyzer) loadWaitEpisodes(ctx context.Context) error {
	if a.pool == nil || a.waitEpisodesLoaded {
		return nil
	}
	ids := make([]string, 0, len(waitClasses))
	for _, class := range waitClasses {
		ids = append(ids, MetricWaitSessions+":"+class)
	}
	rows, err := a.catalog().Query(ctx, `/* pg_sage analyzer */
	    SELECT object_identifier, COALESCE(detail->>'episode_start',''), created_at
	    FROM sage.findings WHERE category=$1 AND status='open'
	    AND object_identifier=ANY($2::text[])`, CategoryWorkloadAnomaly, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ident, stamp string
		var at time.Time
		if err := rows.Scan(&ident, &stamp, &at); err != nil {
			return err
		}
		if episode, err := time.Parse(time.RFC3339, stamp); err == nil {
			at = episode
		}
		a.anomalies[ident] = &anomalyState{open: true, episode: at}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	a.waitEpisodesLoaded = true
	return nil
}
