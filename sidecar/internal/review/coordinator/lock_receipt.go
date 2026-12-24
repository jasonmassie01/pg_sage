package coordinator

import (
	"encoding/json"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
)

// HasLockCheckReceipt mirrors the saved evidence used by lockRequest. A wake
// alone can also mean resume, and an already consumed check cannot run again.
// This reports scheduling evidence only. The worker rechecks its live authority.
func (v *View) HasLockCheckReceipt() bool {
	if v == nil || v.State != "queued" || v.NextWake == nil || v.Deadline.IsZero() ||
		v.NextWake.After(v.Deadline) || v.RemainingCalls < 2 || v.Pack == "" ||
		len(v.Report) == 0 || string(v.Report) == "{}" || string(v.Report) == "null" {
		return false
	}
	var discovery, request *Stage
	for i := range v.Stages {
		s := &v.Stages[i]
		switch s.Name {
		case "lock_started", "lock_result":
			return false
		case "discovery":
			if discovery != nil {
				return false
			}
			discovery = s
		case "lock_recheck":
			if request != nil {
				return false
			}
			request = s
		}
	}
	if request == nil || discovery == nil || request.State != "done" || discovery.State != "done" ||
		request.Attempt <= 0 || request.Attempt != discovery.Attempt {
		return false
	}
	var old Discovery
	var ticket evidence.LockedIndex
	if json.Unmarshal(discovery.Output, &old) != nil ||
		json.Unmarshal(request.Output, &ticket) != nil ||
		!sameBlockedSample(&old, v.Discovery) {
		return false
	}
	p, q := old.Pilot, v.Discovery.Pilot
	return p != nil && q != nil && p.BlockedByLock() && q.BlockedByLock() &&
		p.RunID == v.RunID && p.Database == q.Database && p.Revision == q.Revision &&
		p.QueryID == q.QueryID && p.DatabaseOID == q.DatabaseOID &&
		matchesLockReceipt(ticket, p) && matchesLockReceipt(ticket, q)
}

func matchesLockReceipt(ticket evidence.LockedIndex, p *Pilot) bool {
	return p.Proposal == nil && ticket.Matches(p) &&
		ticket.Held == p.Conflict.Held && ticket.Queued == p.Conflict.Queued
}
