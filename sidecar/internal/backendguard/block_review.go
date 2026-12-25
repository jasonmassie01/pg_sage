package backendguard

import "time"

// LockWitness identifies a specific downstream wait. For a queued change
// also pin the lock request itself, its relation and the reader ahead of it.
type LockWitness struct {
	Role        string    `json:"role"`
	RoleID      uint32    `json:"role_oid"`
	DatabaseID  uint32    `json:"database_oid"`
	WaiterPID   int       `json:"waiter_pid"`
	WaiterStart time.Time `json:"waiter_start"`
	WaiterQuery time.Time `json:"waiter_query_start"`
	WaitSince   time.Time `json:"wait_since"`
	ReaderPID   int       `json:"reader_pid"`
	ReaderStart time.Time `json:"reader_start"`
	Relation    uint32    `json:"relation_oid"`
	LockSince   time.Time `json:"lock_since"`
}

func (w *LockWitness) Valid(pid int, op string) bool {
	if w == nil || w.Role == "" || w.RoleID == 0 || w.DatabaseID == 0 ||
		w.WaiterPID <= 0 || w.WaiterPID == pid || w.WaiterStart.IsZero() ||
		w.WaiterQuery.Before(w.WaiterStart) || w.WaitSince.Before(w.WaiterQuery) {
		return false
	}
	switch op {
	case "cancel":
		return w.ReaderPID > 0 && w.ReaderPID != pid && w.ReaderPID != w.WaiterPID &&
			!w.ReaderStart.IsZero() && w.Relation > 0 && !w.LockSince.IsZero()
	case "terminate":
		return w.ReaderPID == 0 && w.ReaderStart.IsZero() && w.Relation == 0 && w.LockSince.IsZero()
	}
	return false
}
