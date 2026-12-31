package probes

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

// Typed decoders for the rows the causal graph reads. Unavailable
// results are an *UnavailableError, never an empty list; numeric fields
// that are NULL or absent decode as NaN (unknown), never zero.

// LockEdge is one wait edge: WaiterPID waits for a lock BlockerPID holds
// (BlockerPID 0 is a prepared transaction).
type LockEdge struct {
	WaiterPID           int
	WaiterState         string
	LockType            string
	RequestedMode       string
	Relation            string
	BlockerPID          int
	BlockerKind         string
	BlockerState        string
	BlockerWaiting      bool
	BlockerXactAgeS     float64
	BlockerBackendStart time.Time
}

var strongRelationModes = map[string]bool{"AccessExclusiveLock": true,
	"ExclusiveLock": true, "ShareRowExclusiveLock": true, "ShareLock": true}

// StrongRelationWait reports a wait for a DDL-strength relation lock
// (the lock-queue amplifier: every later reader queues behind it).
func (e LockEdge) StrongRelationWait() bool {
	return e.LockType == "relation" && strongRelationModes[e.RequestedMode]
}

// RowWait reports a wait on a row (its transaction id or tuple lock).
func (e LockEdge) RowWait() bool {
	return e.LockType == "transactionid" || e.LockType == "tuple"
}

// LockRoot is one root blocker from lock_chains.
type LockRoot struct {
	PID          int
	Kind         string
	State        string
	XactAgeS     float64
	ChainDepth   int
	TotalBlocked int
}

// LongXact is one open transaction from long_transactions.
type LongXact struct {
	PID       int
	State     string
	XactAgeS  float64
	StateAgeS float64
	Waiting   bool
}

// IdleInTransaction reports an idle (or aborted) open transaction.
func (x LongXact) IdleInTransaction() bool {
	return strings.HasPrefix(x.State, "idle in transaction")
}

// PreparedXact is one prepared transaction in this database.
type PreparedXact struct {
	GIDHash string
	AgeS    float64
	XIDAge  int64
}

// PlanShift is one query's latency before and after its split point
// (its latest plan flip, or mid-window when the plan did not change).
type PlanShift struct {
	QueryID      int64
	PreviousHash string
	CurrentHash  string
	Flipped      bool
	FlippedAt    time.Time
	BeforeCalls  int64
	BeforeMeanMS float64
	AfterCalls   int64
	AfterMeanMS  float64
}

// Ratio is after/before mean latency; NaN when the baseline is unknown.
func (s PlanShift) Ratio() float64 {
	if !(s.BeforeMeanMS > 0) || math.IsNaN(s.AfterMeanMS) {
		return math.NaN()
	}
	return s.AfterMeanMS / s.BeforeMeanMS
}

func rowsFor(res Result, id ID) ([]Row, error) {
	if res.ProbeID != id {
		return nil, fmt.Errorf("result of %s is not %s", res.ProbeID, id)
	}
	if !res.Status.Usable() {
		return nil, &UnavailableError{ProbeID: id, Status: res.Status,
			Reason: res.Reason, Phase: res.Phase, Timing: res.Timing}
	}
	return res.Rows, nil
}

// decodeRows keeps a missing observation distinct from an empty result.
// Never return a partial list when a required field is invalid.
func decodeRows[T any](res Result, id ID, convert func(Row) (T, error)) ([]T, error) {
	rows, err := rowsFor(res, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := make([]T, len(rows))
	for i, r := range rows {
		out[i], err = convert(r)
		if err != nil {
			return nil, fmt.Errorf("%s row %d: %w", id, i+1, err)
		}
	}
	return out, nil
}

// LockEdges decodes a lock_graph result.
func LockEdges(res Result) ([]LockEdge, error) {
	return decodeRows(res, LockGraph, func(r Row) (LockEdge, error) {
		waiter, err := intField(r, "waiter_pid")
		if err != nil {
			return LockEdge{}, err
		}
		blocker, err := intField(r, "blocker_pid")
		return LockEdge{WaiterPID: int(waiter),
			WaiterState: strField(r, "waiter_state"), LockType: strField(r, "lock_type"),
			RequestedMode: strField(r, "requested_mode"), Relation: strField(r, "relation"),
			BlockerPID: int(blocker), BlockerKind: strField(r, "blocker_kind"),
			BlockerState: strField(r, "blocker_state"), BlockerWaiting: boolField(r,
				"blocker_waiting"), BlockerXactAgeS: floatField(r, "blocker_xact_age_s"),
			BlockerBackendStart: timeField(r, "blocker_backend_start")}, err
	})
}

// LockRoots decodes a lock_chains result.
func LockRoots(res Result) ([]LockRoot, error) {
	return decodeRows(res, LockChains, func(r Row) (LockRoot, error) {
		pid, err := intField(r, "root_pid")
		depth, _ := intField(r, "chain_depth")
		blocked, _ := intField(r, "total_blocked")
		return LockRoot{PID: int(pid), Kind: strField(r, "root_kind"),
			State: strField(r, "root_state"), XactAgeS: floatField(r, "root_xact_age_s"),
			ChainDepth: int(depth), TotalBlocked: int(blocked)}, err
	})
}

// LongXacts decodes a long_transactions result.
func LongXacts(res Result) ([]LongXact, error) {
	return decodeRows(res, LongTransactions, func(r Row) (LongXact, error) {
		pid, err := intField(r, "pid")
		return LongXact{PID: int(pid), State: strField(r, "state"),
			XactAgeS: floatField(r, "xact_age_s"), StateAgeS: floatField(r, "state_age_s"),
			Waiting: boolField(r, "waiting")}, err
	})
}

// Prepared decodes a prepared_xacts result.
func Prepared(res Result) ([]PreparedXact, error) {
	return decodeRows(res, PreparedXacts, func(r Row) (PreparedXact, error) {
		age, _ := intField(r, "xid_age")
		return PreparedXact{GIDHash: strField(r, "gid_hash"),
			AgeS: floatField(r, "prepared_age_s"), XIDAge: age}, nil
	})
}

// PlanShifts decodes a plan_regressions result.
func PlanShifts(res Result) ([]PlanShift, error) {
	return decodeRows(res, PlanRegressions, func(r Row) (PlanShift, error) {
		qid, err := intField(r, "queryid")
		bc, _ := intField(r, "before_calls")
		ac, _ := intField(r, "after_calls")
		return PlanShift{QueryID: qid,
			PreviousHash: strField(r, "previous_plan_hash"),
			CurrentHash:  strField(r, "current_plan_hash"),
			Flipped:      boolField(r, "plan_flipped"), FlippedAt: timeField(r, "flipped_at"),
			BeforeCalls: bc, BeforeMeanMS: floatField(r, "before_mean_ms"),
			AfterCalls: ac, AfterMeanMS: floatField(r, "after_mean_ms")}, err
	})
}

func intField(r Row, key string) (int64, error) {
	switch v := r[key].(type) {
	case int64:
		return v, nil
	case int32:
		return int64(v), nil
	case int:
		return int64(v), nil
	case float64:
		// The positive limit rounds up to 2^63 in float64.
		if v >= -0x1p63 && v < 0x1p63 && v == math.Trunc(v) {
			return int64(v), nil
		}
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, nil
		}
	case nil:
		return 0, fmt.Errorf("%s is missing", key)
	}
	return 0, fmt.Errorf("%s is not an integer: %v", key, r[key])
}

func floatField(r Row, key string) float64 {
	switch v := r[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int32:
		return float64(v)
	case int:
		return float64(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	}
	return math.NaN()
}

func strField(r Row, key string) string {
	s, _ := r[key].(string)
	return s
}

func boolField(r Row, key string) bool {
	b, _ := r[key].(bool)
	return b
}

func timeField(r Row, key string) time.Time {
	switch v := r[key].(type) {
	case time.Time:
		return v.UTC()
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
