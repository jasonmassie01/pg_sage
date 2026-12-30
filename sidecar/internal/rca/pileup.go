package rca

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/signalid"
	"github.com/pg-sage/sidecar/internal/urgency"
)

// The observer records the queue before the analyzer filters application names.
func pileupExclusions(configured []string) []string {
	if configured == nil {
		configured = []string{"replication", "patroni"}
	}
	names := append([]string{"pg_sage", "pg_dump", "pg_basebackup", "pg_restore"}, configured...)
	for i := range names {
		names[i] = strings.ToLower(names[i])
	}
	return names
}

func (t *LockChainTicker) earlyPileup(q analyzer.LockChain, at time.Time) bool {
	age := at.Sub(q.OldestWaitSince)
	if q.OnlyAdvisory || q.Protected || q.RootBlockerPID <= 0 || q.TotalBlocked < 3 ||
		q.OldestWaitSince.IsZero() || age < 30*time.Second || age >= urgency.LockWaitThreshold ||
		q.TotalRelations != len(q.LockedRelations) || q.TotalRelations > 1 ||
		(q.TotalRelations == 0 && q.LockedRelation != "") ||
		(q.TotalRelations == 1 && q.LockedRelations[0] != q.LockedRelation) {
		return false
	}
	app := strings.ToLower(q.RootBlockerApp)
	for _, name := range t.safeApps {
		if strings.Contains(app, name) {
			return false
		}
	}
	return true
}

// A successful probe records once. A stale or competing observation cannot page.
// Full findings take precedence, including when several chains share a relation.
func (t *LockChainTicker) withPileups(
	ctx context.Context, before uint64, seen []Incident,
) []Incident {
	if revision, _ := t.waits.Sample(); revision != before+1 {
		return seen
	}
	chains, at, fresh := t.waits.Fresh()
	if !fresh || len(chains) == 0 {
		return seen
	}
	t.eng.mu.Lock()
	defer t.eng.mu.Unlock()
	if revision, _ := t.waits.Sample(); revision != before+1 || ctx.Err() != nil {
		return seen
	}
	covered := make(map[string]bool, len(seen))
	for i := range seen {
		covered[lockEpisode(&seen[i]).Object] = true
	}
	for _, q := range chains {
		if covered[q.LockedRelation] || !t.earlyPileup(q, at) {
			continue
		}
		covered[q.LockedRelation] = true
		seen = t.eng.recordLockIncident(seen, pileupNotice(q, at))
	}
	return seen
}

// Describe the queue only. The regular one-minute finding supplies blocker evidence.
func pileupNotice(q analyzer.LockChain, at time.Time) Incident {
	const signal = signalid.LockContention
	cause := fmt.Sprintf("A lock queue is holding up %d sessions.", q.TotalBlocked)
	var objects []string
	// A transaction-ID wait need not identify a relation. Even a named
	// queue can include other sessions waiting on the transaction itself.
	if q.LockedRelation != "" {
		objects = []string{q.LockedRelation}
		cause += " The queue includes " + q.LockedRelation + "."
	}
	link := ChainLink{Order: 1, Signal: signal, Description: "Lock queue",
		Evidence: fmt.Sprintf("%d blocked, oldest wait %s", q.TotalBlocked,
			at.Sub(q.OldestWaitSince).Truncate(time.Second))}
	inc := buildIncident(at, "critical", []string{signal}, cause, []ChainLink{link},
		objects, "", "")
	inc.liveEvidence = true
	return inc
}
