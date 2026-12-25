package envbind

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestGuidanceAuditOperatorView(t *testing.T) {
	g := guidanceSetup(t)
	s := Service{Binder: g.binder, Resolve: func(_ context.Context, name string) (Database, error) {
		if name != g.member.Name {
			return Database{}, ErrUnknownDatabase
		}
		return g.member, nil
	}}
	if _, err := s.View(g.ctx, "missing"); !errors.Is(err, ErrUnknownDatabase) {
		t.Error("missing registration was accepted")
	}
	var unavailable *Service
	if _, err := unavailable.View(g.ctx, g.member.Name); !errors.Is(err, ErrNoControl) {
		t.Error("missing control was accepted")
	}
	name := g.member.Name
	res, v, err := s.SetLabel(g.ctx, name, EnvDev, "private-first")
	if err != nil || !res.Pending || v.Pending == nil || v.Pending.RequestedBy != "private-first" ||
		!slices.Contains(v.Reasons, "approval_pending") || v.Effective != EnvProd ||
		v.Identity.ProviderRef != g.member.ProviderRef {
		t.Fatal("current approval or restricted evidence lost in operator view")
	}
	g.exec(t, `UPDATE sage.guard_environment_labels SET pending_at=now()-interval '5 minutes'
		WHERE database_id=$1`, g.member.ID)
	v, err = s.View(g.ctx, name)
	if err != nil || v.Pending != nil || v.Effective != EnvProd ||
		!slices.Contains(v.Reasons, "approval_expired") {
		t.Error("operator view presented expired approval as active")
	}
	labelDev(t, g.ctx, g.binder, g.member, EnvDev)
	g.member.ProviderRef = "dle:private-b"
	v, err = s.View(g.ctx, name)
	if err != nil || v.Pending != nil || !v.Critical || v.Effective != EnvProd ||
		v.Live.ProviderRef != "dle:private-b" || v.Identity.ProviderRef != "dle:private-a" {
		t.Fatal("operator view lost the evidence needed to compare old and new targets")
	}
	g.reconcile(t, true)
	g.checkFinding(t, "identity changed", ReasonBindingChanged)
}

func TestGuidanceAuditWeakIdentityCannotResolveConflict(t *testing.T) {
	g := guidanceSetup(t)
	ev := Evidence{Effective: EnvProd, Label: EnvProd, Critical: true,
		Reasons: []string{ReasonTwoLabels}, Conflicts: []Peer{{DatabaseID: "private"}}}
	if err := raiseFinding(g.ctx, g.member, ev); err != nil {
		t.Fatal(err)
	}
	for _, live := range []Identity{{Target: "private-target"}, {ProviderRef: "private-ref"}} {
		now := Evidence{Effective: EnvProd, Label: EnvProd, SetBy: "private-owner", Live: live,
			Snapshot: &live, Strength: live.Strength()}
		if err := resolveFinding(g.ctx, g.member, now); err != nil {
			t.Fatal(err)
		}
		g.checkFinding(t, "conflicting", ReasonTwoLabels)
	}
	_, err := g.binder.SetLabel(g.ctx, g.member, EnvProd, "private-owner")
	if err != nil {
		t.Fatal(err)
	}
	g.reconcile(t, false)
	g.checkClosed(t)
}

func TestGuidanceAuditControlReadError(t *testing.T) {
	g := guidanceSetup(t)
	g.branch(t)
	g.member.ProviderRef = "dle:private-other"
	g.reconcile(t, true)
	g.exec(t, `UPDATE sage.guard_environment_labels SET identity='"private"'::jsonb
		WHERE database_id=$1`, g.member.ID)
	b, err := g.binder.EnvironmentOf(g.ctx, g.member)
	if err == nil || b.Env != EnvProd || !slices.Contains(b.Evidence.Reasons,
		ReasonIdentityUnreadable) {
		t.Fatal("malformed stored identity was trusted")
	}
	rep, err := g.binder.Reconcile(g.ctx, []Database{g.member}, Fence{})
	if err != nil || rep.Failed[g.member.Name] == nil {
		t.Fatal("malformed stored identity did not produce a reconcile error")
	}
	g.checkFinding(t, "different resource", ReasonReceiptMismatch)
	cause, action := b.Denial(EnvStage)
	safeNotice(t, cause+action)
	if !strings.Contains(cause, "could not") || !strings.Contains(action, "operator") {
		t.Fatal("unreadable evidence produced no guidance")
	}
	b.Evidence.Reasons = []string{"private-unknown"}
	cause, action = b.Denial(EnvStage)
	if cause != "" || !strings.Contains(action, "verified") {
		t.Error("unrecognized evidence needs a safe fallback")
	}
	safeNotice(t, cause+action)
}
