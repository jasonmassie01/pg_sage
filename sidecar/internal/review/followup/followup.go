// Package followup compares query-store counters around a linked action.
// It describes observed workload changes and never judges or alters a plan.
package followup

import (
	"context"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

const (
	span       = 30 * time.Minute
	lookback   = 7 * 24 * time.Hour
	readBudget = time.Second
)

// Request comes from the scoped review and its canonical action-log join.
// HistoryID is the persisted partition binding after checking database and role.
type Request struct {
	HistoryID     int
	QueryID       string
	ActionID      int64
	ExecutedAt    *time.Time
	RolledBackAt  *time.Time
	ActionOutcome string
	StepState     string
	Now           time.Time
}

type Report struct {
	QueryID     string  `json:"query_id"`
	ActionID    string  `json:"action_id"`
	Problem     string  `json:"problem,omitempty"`
	Observation *Window `json:"observation,omitempty"`
	Recovery    *Window `json:"recovery,omitempty"`
}

// Window compares two half-open intervals. Recovery deliberately retains
// the pre-execution baseline, even if the original watch was interrupted.
type Window struct {
	State        string    `json:"state"`
	Detail       string    `json:"detail"`
	BaselineFrom time.Time `json:"baseline_from"`
	BaselineTo   time.Time `json:"baseline_to"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Target       *Shift    `json:"target,omitempty"`
	TargetGap    string    `json:"target_gap,omitempty"`
	Peers        *Peers    `json:"peers,omitempty"`
}

// Shift uses deltas wholly within each interval. Samples count distinct
// minute buckets with a positive calls delta. Times are means per call.
type Shift struct {
	BeforeMS      float64  `json:"before_ms"`
	AfterMS       float64  `json:"after_ms"`
	ChangePct     *float64 `json:"change_pct,omitempty"`
	BeforeCalls   string   `json:"before_calls"`
	AfterCalls    string   `json:"after_calls"`
	BeforeSamples int      `json:"before_samples"`
	AfterSamples  int      `json:"after_samples"`
}

// Peers compares the same IDs at the later call counts. Slower counts
// increases of any size. SlowerMS excludes faster peers from the sum.
type Peers struct {
	Observed     int     `json:"observed"`
	Matched      int     `json:"matched"`
	Slower       int     `json:"slower"`
	TimeChangeMS float64 `json:"time_change_ms"`
	SlowerMS     float64 `json:"slower_ms"`
	Slowest      *Peer   `json:"slowest,omitempty"`
}

// Peer is the largest increase in measured time among queries whose
// positive mean at least doubled. Query IDs and counts retain all 64 bits.
type Peer struct {
	QueryID      string  `json:"query_id"`
	BeforeMS     float64 `json:"before_ms"`
	AfterMS      float64 `json:"after_ms"`
	BeforeCalls  string  `json:"before_calls"`
	AfterCalls   string  `json:"after_calls"`
	TimeChangeMS float64 `json:"time_change_ms"`
}

// Read performs no database work for unsigned proposals or pending windows.
// All completed windows share one bounded read and one data snapshot.
func Read(ctx context.Context, st histstore.Store, in Request) *Report {
	if in.ActionID == 0 {
		switch in.StepState {
		case "executed", "judging", "kept", "reverting", "reverted":
			return &Report{Problem: "The executed step lacks a matching action log entry."}
		}
		if in.ExecutedAt != nil || in.RolledBackAt != nil {
			return &Report{Problem: "Check the missing action receipt before comparing."}
		}
		return nil
	}
	id, err := strconv.ParseInt(in.QueryID, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != in.QueryID || in.ActionID < 0 {
		return &Report{Problem: "A valid query and linked action are required."}
	}
	r := &Report{QueryID: in.QueryID, ActionID: strconv.FormatInt(in.ActionID, 10)}
	if r.Problem = validate(st, in); r.Problem != "" {
		return r
	}
	starts, windows := r.schedule(in)
	if len(windows) == 0 {
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	periods, err := readPeriods(ctx, st, starts)
	if err != nil {
		r.Problem = explain(err)
		r.Observation, r.Recovery = nil, nil
		return r
	}
	if len(periods) == 3 {
		guardRecovery(periods[0], periods[1], periods[2])
	}
	for i, w := range windows {
		w.compare(id, periods[0], periods[i+1])
	}
	return r
}

func validate(st histstore.Store, in Request) string {
	scope := st.DatabaseID()
	if pred, _ := st.Bind("{db:q}"); !st.Scoped() && pred != "true" {
		scope = -1
	}
	if st.Err() != nil || st.DB() == nil || in.HistoryID != scope {
		return "History binding unavailable. Check the database, role and history store."
	}
	at := in.ExecutedAt
	if at == nil || at.IsZero() || in.Now.IsZero() || at.After(in.Now) ||
		at.UTC().Year() < 1 || in.Now.UTC().Year() > 9998 {
		return "Check the recorded execution time and database clock."
	}
	if at.Add(-span).Before(in.Now.Add(-lookback)) {
		return "The baseline is outside the seven-day comparison limit."
	}
	switch in.ActionOutcome {
	case "rolled_back", "reverted":
		rb := in.RolledBackAt
		if rb == nil || !rb.After(*at) || rb.After(in.Now) {
			return "Confirm the reversal time in the action log before comparing recovery."
		}
		switch in.StepState {
		case "kept", "executed", "judging", "failed", "reverted", "reverting", "halted":
			return ""
		}
	case "success", "monitoring", "verification_expired":
		if in.RolledBackAt == nil {
			switch in.StepState {
			case "executed", "judging", "kept", "halted":
				return ""
			}
		}
	}
	return "Check the action log for confirmed execution or reversal before comparing."
}

func (r *Report) schedule(in Request) ([]time.Time, []*Window) {
	at := in.ExecutedAt.UTC()
	starts := []time.Time{at.Add(-span)}
	var complete []*Window
	create := func(from time.Time) *Window {
		return &Window{BaselineFrom: starts[0], BaselineTo: at, From: from, To: from.Add(span)}
	}
	r.Observation = create(at)
	if in.RolledBackAt != nil {
		r.Recovery = create(in.RolledBackAt.UTC())
		if r.Recovery.From.Before(r.Observation.To) {
			r.Observation.State = "unavailable"
			r.Observation.Detail = "The reversal interrupted this 30-minute comparison."
		}
	}
	for _, w := range []*Window{r.Observation, r.Recovery} {
		if w == nil || w.State != "" {
			continue
		}
		if in.Now.Before(w.To) {
			w.State = "waiting"
			w.Detail = "Reopen after the full 30 minutes to compare recorded samples."
			continue
		}
		starts = append(starts, w.From)
		complete = append(complete, w)
	}
	return starts, complete
}
