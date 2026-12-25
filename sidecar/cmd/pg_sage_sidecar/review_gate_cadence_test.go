package main

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A first look that never returns cannot block revocation. A 720-hour grade
// interval and zero grade rows still permit an immediate independent evaluation.
func TestQualificationIndependentOfGrades(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"gate_cadence", true}, {"gate_disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) { checkGateRevocation(t, tc.name, tc.enabled) })
	}
}

func checkGateRevocation(t *testing.T, name string, enabled bool) {
	ctx, cancel := context.WithCancel(context.Background())
	rt := reviewRuntime(t, ctx, name, enabled)
	t.Cleanup(func() { cancel(); rt.workers.Wait() })
	rt.cfg.Review.GradeIntervalHours = 720
	rt.cfg.LLM.Enabled = true
	rt.cfg.LLM.Model = "m2"
	_, err := rt.spec.Pool.Exec(ctx, `INSERT INTO sage.review_model_authority
 (model,granted_by) VALUES ('m1','admin')`)
	require.NoError(t, err)
	rt.startReviewGrades(make(chan struct{}), time.Now())
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var revoked bool
		var grades int
		err = rt.spec.Pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL,
 (SELECT count(*) FROM sage.review_run WHERE kind='grade')
 FROM sage.review_model_authority WHERE model='m1'`).Scan(&revoked, &grades)
		require.NoError(t, err)
		require.Equal(t, 0, grades)
		if revoked {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("model change waited for grading")
}

// AT-GATE-1. Insert the second grant only after startup revocation commits.
// No grade, config mutation or manual evaluation can retire it in this fixture.
func TestRecurringQualificationIndependentOfGrades(t *testing.T) {
	if reviewGateTick <= 0 || reviewGateTick > time.Hour/2 {
		t.Fatalf("need two checks per hour, got gate interval %v", reviewGateTick)
	}
	ctx, cancel := context.WithCancel(t.Context())
	rt := reviewRuntime(t, ctx, "gate_recurring", true)
	t.Cleanup(func() { cancel(); rt.workers.Wait() })
	rt.cfg.Review.GradeIntervalHours = 720
	rt.cfg.LLM.Enabled = true
	rt.cfg.LLM.Model = "m2"
	for i, model := range []string{"m1", "m3"} {
		_, err := rt.spec.Pool.Exec(ctx, `INSERT INTO sage.review_model_authority
 (model,granted_by) VALUES ($1,'admin')`, model)
		require.NoError(t, err)
		if i == 0 {
			const tick = 200 * time.Millisecond
			rt.startReviewGradesWithGateInterval(make(chan struct{}), time.Now(), tick)
		}
		awaitGateRevocation(t, rt, model)
	}
}

func awaitGateRevocation(t *testing.T, rt *databaseRuntime, model string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(rt.ctx, 15*time.Second)
	defer cancel()
	for {
		var revoked bool
		var grades int
		err := rt.spec.Pool.QueryRow(ctx, `SELECT a.revoked_at IS NOT NULL AND EXISTS (
 SELECT FROM sage.review_gate g WHERE g.model=a.model AND g.rule='G-M1' AND g.verdict='revoked'),
 (SELECT count(*) FROM sage.review_run WHERE kind='grade')
 FROM sage.review_model_authority a WHERE a.model=$1`, model).Scan(&revoked, &grades)
		require.NoError(t, err)
		require.Equal(t, 0, grades)
		if revoked {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no scheduled revocation of %s while grading was blocked", model)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
