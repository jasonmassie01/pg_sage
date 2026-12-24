package executor

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestAnalyzeProofCustodianDoesNotBorrowObserverRights(t *testing.T) {
	j := newAnalyzeJob(t)
	acting, _ := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("anworker"))
	e := ceilingExecutor(j.pool, 2000).WithActionPool(acting)
	p := CustodianProposal{Feature: "maintenance", SQL: j.sql, TargetObjects: []string{j.obj}}
	out, err := e.SubmitCustodianProposalDecision(t.Context(), p)
	if !errors.Is(err, ErrCustodianProposalWithheld) ||
		!errors.Is(err, ErrMaintenancePrivilegeMissing) || out.Executed || out.ActionID != 0 ||
		out.Decision.BlockedReason != reasonCapabilityMissing {
		t.Fatalf("custodian executed=%v action=%d reason=%s err=%v",
			out.Executed, out.ActionID, out.Decision.BlockedReason, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofCustodianChecksDeclaredTarget(t *testing.T) {
	j := newAnalyzeJob(t)
	e := ceilingExecutor(j.pool, 2000)
	p := CustodianProposal{Feature: "maintenance", SQL: j.sql, TargetObjects: []string{"public.other"}}
	out, err := e.SubmitCustodianProposalDecision(t.Context(), p)
	if !errors.Is(err, ErrCustodianProposalWithheld) || out.Executed || out.ActionID != 0 {
		t.Fatalf("unbound target, executed=%v action=%d err=%v", out.Executed, out.ActionID, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofCustodianStoresMeasuredResult(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	e := ceilingExecutor(j.pool, 2000)
	e.WithDatabaseName("custodian")
	p := CustodianProposal{Feature: "maintenance", SQL: j.sql, TargetObjects: []string{j.obj}}
	out, err := e.SubmitCustodianProposalDecision(t.Context(), p)
	if err != nil || !out.Executed || out.ActionID <= 0 || out.HandedOff {
		t.Fatalf("authorized action executed=%v id=%d err=%v", out.Executed, out.ActionID, err)
	}
	requireAnalyzeProof(t, j.pool, out.ActionID, j.obj)
}
