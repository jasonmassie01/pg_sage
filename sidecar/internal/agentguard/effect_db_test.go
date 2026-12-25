package agentguard

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestGuardEffectRegistryLossBlocksBlindRotation(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	ctx := t.Context()
	_, err := f.super.Exec(ctx, "REVOKE INSERT ON sage.action_log FROM "+ident(f.adminName))
	require.NoError(t, err)
	out, err := f.manager.Ensure(ctx, f.request(p))
	if !errors.Is(err, executor.ErrExecutedButUnrecorded) || out.ActionID != 0 ||
		!f.roleExists(t, p.BrokerRole()) {
		t.Fatalf("ensure id=%d error=%v", out.ActionID, err)
	}
	var state, prior string
	err = f.super.QueryRow(ctx, `SELECT state,pre_state::text FROM sage.execution_attempt
    WHERE pre_state->>'principal_id'=$1 AND effect_kind='guard_role_ensure'`, p.ID).
		Scan(&state, &prior)
	require.NoError(t, err)
	require.Equal(t, "executed_but_unrecorded", state)
	_, password, err := f.brokerLogin(t, p)
	require.NoError(t, err)
	if strings.Contains(prior, password) || strings.Contains(prior, "SCRAM-SHA") {
		t.Fatal("attempt stored a credential")
	}
	req := f.request(p)
	req.RotateCredential = true
	_, err = f.manager.Ensure(ctx, req)
	require.ErrorIs(t, err, executor.ErrIndeterminate)
	_, again, err := f.brokerLogin(t, p)
	require.NoError(t, err)
	if again != password {
		t.Fatal("rotated a credential despite unresolved effect")
	}
}

func TestGuardEffectConcurrentEnsureRotatesOnce(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	ready := make(chan struct{})
	done := make(chan int, 3)
	for range cap(done) {
		go func() {
			<-ready
			res, err := f.manager.Ensure(t.Context(), f.request(p))
			switch {
			case err != nil || res.ActionID <= 0:
				t.Errorf("ensure id=%d error=%v", res.ActionID, err)
				done <- 0
			case res.Rotated:
				done <- 1
			default:
				done <- 0
			}
		}()
	}
	close(ready)
	total := 0
	for range cap(done) {
		total += <-done
	}
	require.Equal(t, 1, total)
	who, _, err := f.brokerLogin(t, p)
	require.NoError(t, err)
	require.Equal(t, p.BrokerRole(), who)
}

func TestGuardEffectStartRequiredBeforeCreate(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	_, err := f.super.Exec(t.Context(), "REVOKE INSERT ON sage.execution_attempt FROM "+
		ident(f.adminName))
	require.NoError(t, err)
	out, err := f.manager.Ensure(t.Context(), f.request(p))
	if err == nil || out.ActionID != 0 || f.roleExists(t, p.BrokerRole()) {
		t.Fatalf("effect despite missing attempt: id=%d error=%v", out.ActionID, err)
	}
}

func TestGuardEffectCaptureBeforeRetirement(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	ctx := t.Context()
	result, err := f.manager.Ensure(ctx, f.request(p))
	require.NoError(t, err)
	_, err = f.manager.Retire(ctx, f.request(p))
	require.NoError(t, err)
	var n int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.execution_attempt a
   JOIN sage.action_log l ON l.id=a.action_id
   WHERE a.state='recorded' AND a.effect_kind=l.action_type AND
     a.pre_state->>'principal_id'=$1 AND
      ((l.id=$2 AND jsonb_array_length(a.pre_state->'roles')=0) OR
      (a.effect_kind='guard_role_retire' AND jsonb_array_length(a.pre_state->'roles')=2))`,
		p.ID, result.ActionID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.False(t, f.roleExists(t, p.BrokerRole()))
}

func TestGuardEffectContainmentAndUnfreeze(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	ctx := t.Context()
	_, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	a, b := f.newAdmin(t), f.newAdmin(t)
	initial, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "incident closed"))
	require.NoError(t, err)
	require.True(t, initial.Pending)
	restored, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, b, "verified"))
	require.NoError(t, err)
	require.True(t, restored.Applied)
	var n int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.execution_attempt a
   JOIN sage.action_log l ON l.id=a.action_id WHERE a.effect_kind=l.action_type
   AND l.principal_id=$1 AND a.state='recorded' AND
   (l.id=$2 OR a.effect_kind LIKE 'guard_kill%')`, p.ID, restored.Clusters[0].ActionID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 2, n)
}
