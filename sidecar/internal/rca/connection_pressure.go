package rca

import (
	"fmt"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/signalid"
)

func logConnection(s *Signal) Incident {
	switch stringMetric(s, "limit_scope") {
	case "role":
		issue := logTreeSimple(s, "warning",
			"An app reached its connection limit. Check its pool size and role budget.", "moderate")
		issue.AffectedObjects = append([]string{"app_limit"}, issue.AffectedObjects...)
		return issue
	case "database":
		return logTreeSimple(s, "critical", "This database reached its connection limit.", "high_risk")
	default:
		issue := logTreeSimple(s, "critical", "PostgreSQL refused new connections. Check available slots.",
			"high_risk")
		issue.SignalIDs = append(issue.SignalIDs, signalid.ConnectionsHigh)
		issue.liveEvidence = true
		return issue
	}
}

func connectionEvidence(p *collector.SessionPressure) string {
	return fmt.Sprintf("%d of %d usable connections are occupied. %d wait for locks.",
		p.Used, p.Usable, p.Waiting)
}

func openTransactions(s *Signal, p *collector.SessionPressure) *Incident {
	if p == nil || p.Owner == "" || p.LeftOpen < 3 || p.LeftOpen > p.Used || p.LeftOpen <= p.Used/2 {
		return nil
	}
	text := fmt.Sprintf("The app %q left %d transactions open.", p.Owner, p.LeftOpen)
	row := buildIncident(s.FiredAt, s.Severity, []string{signalid.ConnectionsHigh}, text,
		[]ChainLink{{Order: 1, Signal: signalid.ConnectionsHigh, Description: text,
			Evidence: connectionEvidence(p)}}, []string{"pg_stat_activity"}, "", "moderate")
	return &row
}

// Preserve rate evidence for explaining disk and copy pressure. A high
// write rate with WAL recycling alone cannot establish space exhaustion.
func withWALContext(candidates []Incident) []Incident {
	out := candidates[:0]
	var rate ChainLink
	for _, inc := range candidates {
		if len(inc.SignalIDs) == 1 && inc.SignalIDs[0] == signalid.WALGrowthSpike {
			if len(inc.CausalChain) > 0 {
				rate = inc.CausalChain[0]
			}
			continue
		}
		out = append(out, inc)
	}
	if rate.Signal != "" {
		for i := range out {
			inc := &out[i]
			if containsSignal(inc.SignalIDs, signalid.LogDiskFull) ||
				containsSignal(inc.SignalIDs, signalid.ReplicationLagIncreasing) {
				rate.Order = len(inc.CausalChain) + 1
				inc.CausalChain = append(inc.CausalChain, rate)
			}
		}
	}
	return out
}
