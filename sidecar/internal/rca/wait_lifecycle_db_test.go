package rca

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/signalid"
)

const (
	waitBuffer = "buffer_contention"
	waitWAL    = "wal_write_contention"
	waitLock   = "lock_manager_contention"
)

// The samples are synthetic. Each restart and competing owner reads and writes
// a real isolated store. Interleaving them fixes which observed row is stale.
type waitStore struct {
	*pgxpool.Pool
	ctx  context.Context
	name string
	at   time.Time
}

func newWaitStore(t *testing.T) (*waitStore, *Engine, string) {
	t.Helper()
	p, ctx := lifecycleDB(t)
	e, db := lifecycleEngine(t, p)
	s := &waitStore{Pool: p, ctx: ctx, name: db, at: time.Now().UTC().Truncate(time.Second)}
	if err := e.Hydrate(ctx, p); err != nil {
		t.Fatal(err)
	}
	first := s.hot(t, e, "", waitBuffer, 0)
	s.save(t, e)
	return s, e, first.ID
}

func (s *waitStore) restart(t *testing.T) *Engine {
	t.Helper()
	e := testEngine()
	e.WithDatabaseName(s.name)
	if err := e.Hydrate(s.ctx, s.Pool); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	return e
}

func (s *waitStore) save(t *testing.T, e *Engine) {
	t.Helper()
	if err := e.PersistIncidents(s.ctx, s.Pool); err != nil {
		t.Fatalf("persist: %v", err)
	}
}

func (s *waitStore) hot(t *testing.T, e *Engine, id, class string, minutes int) Incident {
	t.Helper()
	e.ObserveWaitPoll(false)
	inc, ok := e.ObserveEpisode(s.ctx, Episode{
		IncidentID: id, Signal: signalid.SRELWLockContention, Severity: "warning",
		RootCause: "waiting on " + class, Evidence: "12 sessions on " + class, WaitClass: class,
		ObservedAt: s.at.Add(time.Duration(minutes) * time.Minute),
	})
	if !ok || inc.ID == "" {
		t.Fatalf("missing wait incident for %q at %d", class, minutes)
	}
	return inc
}

func (s *waitStore) require(t *testing.T, id, class string, revision, count, minutes int) {
	t.Helper()
	var rev, n int
	var cause, evidence, severity, storedClass string
	var at time.Time
	err := s.QueryRow(s.ctx, `SELECT COALESCE((causal_chain->0->>'wait_revision')::int,0),
		occurrence_count,root_cause,causal_chain->0->>'evidence',severity,
		causal_chain->0->>'wait_class',last_detected_at FROM sage.incidents
		WHERE id=$1 AND database_name=$2 AND resolved_at IS NULL`, id, s.name).
		Scan(&rev, &n, &cause, &evidence, &severity, &storedClass, &at)
	if err != nil || rev != revision || n != count || cause != "waiting on "+class ||
		evidence != "12 sessions on "+class || severity != "warning" || storedClass != class ||
		!at.Equal(s.at.Add(time.Duration(minutes)*time.Minute)) {
		t.Fatalf("wait %s: rev=%d count=%d class=%q cause=%q evidence=%q level=%s at=%v err=%v",
			id, rev, n, storedClass, cause, evidence, severity, at, err)
	}
}

func TestWaitLifecycleRestart(t *testing.T) {
	s, _, id := newWaitStore(t)
	for minute := 1; minute <= 6; minute++ {
		e := s.restart(t)
		e.ObserveWaitPoll(false) // first warming or failed poll
		inc := s.hot(t, e, "", waitBuffer, minute)
		if inc.ID != id || inc.OccurrenceCount != 1 {
			t.Errorf("restart %d synthesized recurrence: id=%s x%d", minute,
				inc.ID, inc.OccurrenceCount)
		}
		e.escalate()
		s.save(t, e)
	}
	s.require(t, id, waitBuffer, 0, 1, 6)
	e := s.restart(t)
	s.hot(t, e, "", waitWAL, 7)
	s.save(t, e)
	s.require(t, id, waitWAL, 1, 1, 7)
	e.ObserveWaitPoll(true) // positive cooling, unlike a detector restart
	e.ObserveWaitPoll(false)
	s.hot(t, e, "", waitWAL, 8)
	s.hot(t, e, id, waitWAL, 9)
	s.save(t, e)
	s.require(t, id, waitWAL, 1, 2, 9)
	e.ObserveWaitPoll(true)
	e.gracePeriodLeft = 0
	for i := 0; i < 3; i++ {
		e.autoResolve(e.consumeFastFired(map[string]bool{}))
	}
	s.save(t, e)
	rows := incidentRows(t, s.ctx, s.Pool, s.name)
	if len(rows) != 1 || rows[0].resolvedAt == nil || rows[0].occurrences != 2 {
		t.Fatalf("expected the actual recovery of one incident after two episodes: %+v", rows)
	}
}

func TestWaitLifecycleCompetingWriters(t *testing.T) {
	for _, mode := range []string{"older", "peer revision", "old class", "stale close"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, id := newWaitStore(t)
			peer := s.restart(t)
			rec := &recordingDispatcher{}
			peer.WithDispatcher(rec)
			switch mode {
			case "older":
				s.hot(t, peer, id, waitBuffer, 1)
			case "peer revision":
				s.hot(t, peer, id, waitLock, 3) // divergent revision 1
			case "old class":
				s.hot(t, peer, id, waitBuffer, 3) // later clock, stale predecessor
			case "stale close":
				peer.ObserveWaitPoll(true)
				peer.gracePeriodLeft = 0
				peer.autoResolve(nil)
				peer.autoResolve(nil)
			}
			s.hot(t, owner, id, waitWAL, 2)
			s.save(t, owner)
			s.require(t, id, waitWAL, 1, 1, 2)
			s.save(t, peer)
			s.require(t, id, waitWAL, 1, 1, 2)
			if len(rec.byType("incident_resolved")) > 0 {
				t.Fatal("stale owner dispatched a false recovery")
			}
			s.hot(t, peer, id, waitBuffer, 4)
			s.save(t, peer)
			s.require(t, id, waitBuffer, 2, 1, 4)
		})
	}
}

func TestWaitLifecycleMalformedRevision(t *testing.T) {
	for _, revision := range []string{`"bad"`, `-1`, `null`, `"3"`, `9223372036854775808`} {
		t.Run(revision, func(t *testing.T) {
			s, owner, id := newWaitStore(t)
			ep := checkpointEpisode(0)
			ep.ObservedAt = s.at
			healthy, ok := owner.ObserveEpisode(s.ctx, ep)
			if !ok {
				t.Fatal("missing independent checkpoint")
			}
			s.save(t, owner)
			_, err := s.Exec(s.ctx, `UPDATE sage.incidents SET causal_chain =
				jsonb_set(causal_chain,'{0,wait_revision}',$1::jsonb) WHERE id=$2`, revision, id)
			if err != nil {
				t.Fatal(err)
			}
			before := incidentXmin(t, s.ctx, s.Pool, id)
			peer := s.restart(t)
			active := peer.ActiveIncidents()
			if len(active) != 1 || active[0].ID != healthy.ID {
				t.Fatalf("only independent incident should be active: %+v", active)
			}
			_, opened := peer.ObserveEpisode(s.ctx, Episode{
				Signal: signalid.SRELWLockContention, Severity: "warning", WaitClass: waitBuffer,
				RootCause: "another buffer wait", ObservedAt: s.at.Add(time.Minute),
			})
			if opened {
				t.Fatal("damaged open wait was replaced by a duplicate incident")
			}
			s.save(t, peer)
			if after := incidentXmin(t, s.ctx, s.Pool, id); before != after {
				t.Errorf("invalid evidence was rewritten: %s -> %s", before, after)
			}
		})
	}
}
