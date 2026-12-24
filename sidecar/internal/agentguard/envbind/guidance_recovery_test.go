package envbind

import (
	"errors"
	"strings"
	"testing"
)

func TestGuidanceRecoveryAfterConflicts(t *testing.T) {
	g := guidanceSetup(t)
	labelDev(t, g.ctx, g.binder, g.member, EnvDev)
	h := g
	h.member.ID = newID(t, g.control, g.member.Pool)
	h.member.Name = "private-peer"
	pair := []Database{g.member, h.member}
	rep, err := g.binder.Reconcile(g.ctx, pair, Fence{})
	if err != nil || len(rep.Failed) != 0 || len(rep.Critical) != 2 {
		t.Fatalf("expected two conflicted registrations, got %d", len(rep.Critical))
	}
	g.checkFinding(t, "conflicting", ReasonTwoLabels)
	h.checkFinding(t, "conflicting", ReasonTwoLabels)
	// A missing lease must preserve both findings even after a confirmed
	// production classification has resolved the conflicting labels.
	r, err := g.binder.SetLabel(g.ctx, g.member, EnvProd, "private-owner")
	if err != nil || !r.Applied || r.Pending {
		t.Fatal("production classification did not apply immediately")
	}
	lost := Fence{Scope: "private-unused-scope", Holder: "private-lost", Epoch: 43}
	if _, err := g.binder.Reconcile(g.ctx, pair, lost); !errors.Is(err, ErrFenced) {
		t.Fatal("lost leadership must fence recovery")
	}
	g.checkFinding(t, "conflicting", ReasonTwoLabels)
	h.checkFinding(t, "conflicting", ReasonTwoLabels)
	g.reconcile(t, false)
	h.reconcile(t, false)
	g.checkClosed(t)
	h.checkClosed(t)
}

func TestGuidanceRecoverySurvivesLabelLoss(t *testing.T) {
	g := guidanceSetup(t)
	g.branch(t)
	g.member.ProviderRef = "dle:private-b"
	g.reconcile(t, true)
	g.checkFinding(t, "different resource", ReasonReceiptMismatch)
	g.exec(t, "DELETE FROM sage.guard_environment_labels WHERE database_id=$1", g.member.ID)
	g.reconcile(t, false)
	g.checkFinding(t, "different resource", ReasonReceiptMismatch)
	// A fresh default prod row cannot retire a lost proof. A deliberate
	// choice to classify the current identity as production can.
	result, err := g.binder.SetLabel(g.ctx, g.member, EnvProd, "private-owner")
	if err != nil || !result.Applied {
		t.Fatal("explicit production classification was not applied")
	}
	g.reconcile(t, false)
	g.checkClosed(t)
}

func TestGuidanceRecoveryPendingAboveLimit(t *testing.T) {
	g := guidanceSetup(t)
	result, err := g.binder.SetLabel(g.ctx, g.member, EnvDev, "private-admin")
	if err != nil || !result.Pending || result.Applied {
		t.Fatalf("request unexpectedly applied, error %v", err)
	}
	for _, want := range []string{"pending", "expired"} {
		if want == "expired" {
			g.exec(t, `UPDATE sage.guard_environment_labels SET pending_at=now()-interval '2 minutes'
				WHERE database_id=$1`, g.member.ID)
		}
		b, err := g.binder.EnvironmentOf(g.ctx, g.member)
		if err != nil || b.Env != EnvProd {
			t.Fatal("request alone changed production classification")
		}
		cause, action := b.Denial(EnvStage)
		if !strings.Contains(cause, want) || !strings.Contains(action, "review") {
			t.Fatalf("missing actionable review state for %s", want)
		}
		safeNotice(t, cause+action)
		cause, action = b.Denial(EnvBranch)
		if !strings.Contains(cause, "exceeds") || !strings.Contains(action, "verified") ||
			strings.Contains(action, "review") {
			t.Error("pending dev would still exceed branch ceiling")
		}
		safeNotice(t, cause+action)
	}
}
