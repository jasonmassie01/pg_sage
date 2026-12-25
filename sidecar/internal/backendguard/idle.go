package backendguard

import "time"

// IdleBlock binds one transaction and one actual waiting client to the
// operator review. A waiter count or a session PID alone is insufficient.
type IdleBlock struct {
	StateChange      time.Time `json:"state_change"`
	TransactionStart time.Time `json:"xact_start"`
	WaiterPID        int       `json:"waiter_pid"`
	WaiterStart      time.Time `json:"waiter_start"`
}

func (i *IdleBlock) Valid(pid int, backend, query time.Time) bool {
	if i == nil || i.WaiterPID <= 0 || i.WaiterPID == pid || i.WaiterStart.IsZero() ||
		i.TransactionStart.IsZero() || i.StateChange.IsZero() {
		return false
	}
	// The transaction may start a few microseconds after the statement
	// timestamp of an initial BEGIN. Both must belong to the same session.
	return !i.TransactionStart.Before(backend) && !i.StateChange.Before(query) &&
		!i.StateChange.Before(i.TransactionStart)
}
