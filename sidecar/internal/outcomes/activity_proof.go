package outcomes

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Measurement is the pair behind this exact verifier decision. Neither
// raw comparison evidence nor evidence belonging to another step is sent.
type Measurement struct {
	Metric      string     `json:"metric"`
	Before      float64    `json:"before"`
	After       float64    `json:"after"`
	BeforeCalls string     `json:"before_calls,omitempty"`
	AfterCalls  string     `json:"after_calls,omitempty"`
	WindowStart *time.Time `json:"window_start,omitempty"`
	WindowEnd   *time.Time `json:"window_end,omitempty"`
}

// ActivityWatch carries a due time only for a linked, incomplete verification.
type ActivityWatch struct {
	State    string     `json:"state"`
	Next     *time.Time `json:"next,omitempty"`
	Deadline *time.Time `json:"deadline,omitempty"`
}

type activityProof struct {
	decidedAt, start, end *time.Time
	before, after         []byte
	watchState            string
	next, deadline        *time.Time
}

func (p *activityProof) targets() []any {
	return []any{&p.decidedAt, &p.start, &p.end, &p.before, &p.after,
		&p.watchState, &p.next, &p.deadline}
}

func (s *activityScan) evidence(a *ActivityRow, now time.Time) {
	if a.Verdict == VerdictPending && !a.Outstanding && a.RollbackState != RollbackRolledBack {
		a.Watch = s.proof.watch(a.ExecutedAt, now, s.outcome)
	}
	if a.Measured == nil {
		return
	}
	p := &s.proof
	if p.decidedAt == nil || a.DecidedAt == nil || !p.decidedAt.Equal(*a.DecidedAt) ||
		p.decidedAt.Before(a.ExecutedAt) {
		a.Measured = nil
		a.MeasuredReason = "The recorded measurement belongs to a different decision."
		return
	}
	var raw observation
	if err := json.Unmarshal(s.observed, &raw); err != nil {
		return
	}
	delta, ok := raw.percent()
	if !ok {
		return
	}
	if math.Abs(delta-a.Measured.ChangePct) > 0.051 {
		a.Measured = nil
		a.MeasuredReason = "The stored percentage and before/after readings disagree."
		return
	}
	m := &Measurement{Metric: raw.Metric, Before: *raw.Before, After: *raw.After}
	if raw.Metric == verify.MetricMeanExecTime {
		before, after := callsFor(p.before, m.Before), callsFor(p.after, m.After)
		if before != "" && after != "" {
			m.BeforeCalls, m.AfterCalls = before, after
		}
	}
	if p.start != nil && p.end != nil && p.start.Before(*p.end) && !p.end.After(*p.decidedAt) {
		start, end := p.start.UTC(), p.end.UTC()
		m.WindowStart, m.WindowEnd = &start, &end
	}
	a.Measurement = m
}

func (p *activityProof) watch(executed, now time.Time, status string) *ActivityWatch {
	w := &ActivityWatch{State: "unconfirmed"}
	if status == "monitoring" && p.watchState == "" {
		w.State = "monitoring"
	}
	if p.next == nil || p.deadline == nil || p.next.After(*p.deadline) ||
		p.next.Before(executed) || (p.watchState != "extended" && p.watchState != "pending") {
		return w
	}
	next, deadline := p.next.UTC(), p.deadline.UTC()
	w.State, w.Next, w.Deadline = p.watchState, &next, &deadline
	if !now.Before(deadline) {
		w.State = "overdue"
	}
	return w
}

func callsFor(data []byte, mean float64) string {
	var sample struct {
		Mean  *float64 `json:"mean_ms"`
		Calls int64    `json:"calls"`
	}
	if len(data) == 0 || json.Unmarshal(data, &sample) != nil || sample.Mean == nil ||
		*sample.Mean != mean || sample.Calls <= 0 {
		return ""
	}
	return strconv.FormatInt(sample.Calls, 10)
}
