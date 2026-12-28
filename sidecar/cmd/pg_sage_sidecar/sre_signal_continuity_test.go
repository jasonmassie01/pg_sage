package main

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/sre"
)

// The detector and the SQL-backed investigation source must agree about a
// changed cause under one ongoing incident. No notification leaves the store.
func TestSignalContinuityWaitClass(t *testing.T) {
	pool, ctx, db, _, _ := episodeFixture(t)
	cfg := composedConfig("standalone")
	log := func(string, string, ...any) {}
	eng := rca.NewEngine(&cfg.RCA, log)
	eng.WithDatabaseName(db)
	p := &signalWaitProbe{at: time.Now().Add(-time.Minute)}
	d, err := sre.NewReactiveDetector(p, db, sre.DefaultDetectorConfig(), log)
	if err != nil {
		t.Fatal(err)
	}
	d.WithIncidents(newEpisodeIncidents(eng, pool, log))
	poll := func(state string) sre.Trigger {
		p.at, p.state = p.at.Add(time.Second), state
		got, err := d.Triggers(ctx)
		if err != nil || len(got) > 1 {
			t.Fatalf("poll: %+v %v", got, err)
		}
		if len(got) == 0 {
			return sre.Trigger{}
		}
		if err := eng.PersistIncidents(ctx, pool); err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	first := sustainedWait(t, poll, "hot")
	changed := sustainedWait(t, poll, "buffer")
	if first.IncidentID == "" || first.IncidentID != changed.IncidentID ||
		first.IdempotencyKey == changed.IdempotencyKey ||
		!strings.Contains(strings.ToLower(changed.Subject), "buffer") {
		t.Errorf("new cause must be investigated on the same case: %+v -> %+v", first, changed)
	}
	if again := poll("buffer"); again.IdempotencyKey != changed.IdempotencyKey {
		t.Errorf("same cause started another investigation: %+v", again)
	}
	var root, evidence string
	var count int
	err = pool.QueryRow(ctx, `SELECT root_cause,causal_chain->0->>'evidence',occurrence_count
        FROM sage.incidents WHERE id=$1::uuid AND resolved_at IS NULL`,
		first.IncidentID).Scan(&root, &evidence, &count)
	if err != nil || count != 1 || !strings.Contains(strings.ToLower(root), "buffer") ||
		!strings.Contains(evidence, "BufferShared") || !strings.Contains(evidence, "12 backends") ||
		strings.Contains(evidence, "WALWrite") {
		t.Errorf("stale persisted cause %q, chain %q, count %d: %v", root, evidence, count, err)
	}
	current, err := sre.NewPGTriggerSource(pool, db).Triggers(ctx)
	if err != nil || len(current) != 1 || current[0] != changed {
		t.Fatalf("reloaded trigger: %v %v, want %+v", current, err, changed)
	}
}

func sustainedWait(t *testing.T, poll func(string) sre.Trigger, state string) sre.Trigger {
	t.Helper()
	if poll(state).IncidentID != "" || poll(state).IncidentID != "" {
		t.Fatalf("unconfirmed cause %s triggered early", state)
	}
	return poll(state)
}
