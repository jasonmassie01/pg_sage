package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A real snapshot OID can arrive as the collector's uint32, a JSON-decoded
// recommendation, or the number-preserving manual finding.
func admittedAnalyzeJob(t *testing.T, j analyzeJob) (analyzeAdmission, map[string]any) {
	t.Helper()
	ctx := t.Context()
	before := map[string]any{}
	if err := j.exec.captureEffectTarget(ctx, j.sql, before); err != nil {
		t.Fatal(err)
	}
	target, ok := before["effect_target"].(effectTarget)
	if !ok || target.TableOID == 0 {
		t.Fatal("missing physical approval target")
	}
	number := json.Number(strconv.FormatUint(uint64(target.TableOID), 10))
	var a *analyzeAdmission
	for _, value := range []any{target.TableOID, float64(target.TableOID), number} {
		detail := map[string]any{"analyze_relid": value}
		var err error
		a, err = j.exec.admitAnalyze(ctx, j.sql, j.obj, detail, ActionPolicyDecision{})
		if err != nil || a == nil || a.Relation != target.TableOID {
			t.Fatalf("real OID %T rejected: %+v %v", value, a, err)
		}
	}
	j.update(t, j.sql, `{"analyze_relid":`+string(number)+"}")
	before["analyze_admission"] = *a
	return *a, before
}

func TestAnalyzeProofCancelledSemaphoreHasNoEffect(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	a, before := admittedAnalyzeJob(t, j)
	sem := make(chan struct{}, 1)
	j.exec.WithAnalyzeSemaphore(sem)
	sem <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := j.exec.executeAnalyze(ctx, j.sql, before, ActionPolicyDecision{})
	if !errors.Is(err, context.Canceled) || len(sem) != 1 ||
		checkAnalyzeCooldown(j.exec.analyzeKey(a), 1) {
		t.Fatalf("cancelled semaphore admission state, held=%d err=%v", len(sem), err)
	}
	j.untouched(t)
	<-sem
	id, err := j.manual(t.Context())
	if id <= 0 || err != nil || len(sem) != 0 {
		t.Fatalf("eligible run after cancel: id=%d held=%d err=%v", id, len(sem), err)
	}
	requireAnalyzeProof(t, j.pool, id, j.obj)
}

func TestAnalyzeProofReplacementAfterAdmission(t *testing.T) {
	j := newAnalyzeJob(t)
	a, before := admittedAnalyzeJob(t, j)
	ctx := t.Context()
	mustExec(t, j.pool, ctx, "DROP TABLE "+j.obj+"; CREATE TABLE "+j.obj+" (a int,b int)")
	err := j.exec.executeAnalyze(ctx, j.sql, before, ActionPolicyDecision{})
	if !errors.Is(err, errTargetChanged) || checkAnalyzeCooldown(j.exec.analyzeKey(a), 1) {
		t.Fatalf("stale identity retained after waiting, err=%v", err)
	}
	var p analyzeExecution
	p.confirm(ctx, j.pool, a)
	if p.Verified || p.Reason == "" {
		t.Fatalf("replacement confirmed %+v", p)
	}
	j.untouched(t)
}

func TestAnalyzeProofCounterAndLockAreIndependent(t *testing.T) {
	j := newAnalyzeJob(t)
	a, _ := admittedAnalyzeJob(t, j)
	ctx := t.Context()
	tx, err := j.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var p analyzeExecution
	guard := applyDDLOpts([]DDLOption{p.guard(a, 100)})
	if err = guard.before(ctx, tx); err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	err = guard.after(ctx, tx) // no command ran
	if err == nil || !strings.Contains(err.Error(), "did not hold") {
		t.Fatalf("missing target lock accepted, err=%v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	p.confirm(wait, j.pool, a)
	if p.Verified || p.Reason == "" || p.After.Count != p.Before.Count {
		t.Fatalf("unmoved counter credited %+v", p)
	}
	j.untouched(t)
}
