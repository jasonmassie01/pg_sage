package analyzer

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
)

func (r *upgradeDelivery) passCheck(t *testing.T) error {
	t.Helper()
	a := r.source.a
	upgradeReview(a)
	a.eval.observeIdentities(upgradeCategory, r.old.ObjectIdentifier)
	return a.finalizeCycle(t.Context(), nil, map[string]bool{upgradeCategory: true})
}

func (r *upgradeDelivery) recoveryReceipt(t *testing.T, accepted int) {
	t.Helper()
	checkNoticeCount(t, r.source, 1)
	const q = `SELECT n.accepted_channels FROM sage.subscription_notice n
        JOIN sage.findings f ON f.id=n.finding_id AND f.created_at=n.finding_created_at
        WHERE n.database_name='orders' AND n.category='upgrade_readiness'
          AND n.object_identifier=$1 AND n.closing AND NOT n.retired AND n.attempt=1
          AND f.status='resolved' AND f.detail->>'resolution' IS NULL`
	var ids []int32
	err := r.source.a.pool.QueryRow(t.Context(), q, r.old.ObjectIdentifier).Scan(&ids)
	if err != nil || len(ids) != accepted {
		t.Fatalf("expected a resolved check with %d accepted channels, got %v: %v",
			accepted, ids, err)
	}
	if accepted == 1 {
		var name string
		const channel = `SELECT name FROM sage.notification_channels WHERE id=$1`
		err := r.control.QueryRow(t.Context(), channel, ids[0]).Scan(&name)
		if err != nil || name != "first" {
			t.Fatalf("wrong channel receipt %q: %v", name, err)
		}
	}
}

func (r *upgradeDelivery) checkRecovery(t *testing.T, e notify.Event) {
	t.Helper()
	if !e.Resolve || e.Type != "finding_resolved" || !strings.HasPrefix(e.Subject, "Resolved") ||
		e.Data["database"] != "orders" || e.Data["category"] != upgradeCategory ||
		e.Data["object"] != r.old.ObjectIdentifier || e.Data["resolution"] != nil ||
		e.Severity != r.old.Severity || strings.Contains(e.Body, "unverified") {
		t.Fatal("a passing check must resolve the original warning without a retirement")
	}
	assertUpgradeEpisode(t, r.source.a, e)
}

// CHECK-01. A refused lookup is the only fault. Restore the channel in a
// fresh dispatcher before another upgrade evaluation, still in quiet hours.
func TestUpgradeRecoveryQuietRetry(t *testing.T) {
	for i, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			channels := i + 1
			r := newUpgradeDelivery(t, channels == 2)
			r.open(t, channels)
			r.quiet(t)
			r.refuseChannel(t, name)
			err := r.passCheck(t)
			if err == nil || !strings.Contains(err.Error(), "refused on 1") {
				t.Errorf("missing per-channel refusal for a confirmed recovery: %v", err)
			}
			r.routes(t, channels, 1)
			r.waiting(t, 0, 0, channels-1)
			r.recoveryReceipt(t, channels-1)
			r.channel(t, "new")
			next, d := r.restart(t)
			r.d = d
			r.quiet(t)
			next.a.ResumeSubscriptionNotices(t.Context())
			next.a.ResumeSubscriptionNotices(t.Context())
			checkNoticeCount(t, next, 0)
			r.routes(t, channels, 0)
			r.waiting(t, 0, 0, channels)
			r.drain(t, 0)
			r.morning(t, channels)
			if len(r.sink.calls) != channels*2 {
				t.Fatalf("expected one warning and one recovery per original channel, got %d",
					len(r.sink.calls))
			}
			if channels == 2 {
				r.checkClosedRoutes(t)
			}
			for _, e := range r.sink.calls[channels:] {
				r.checkRecovery(t, e)
			}
		})
	}
}

// CHECK-02. If the recovery cannot be recorded, a later pass must still
// have an open source to resolve. No recovery can escape the failed write.
func TestUpgradeRecoveryWriteFailure(t *testing.T) {
	r := newUpgradeDelivery(t, false)
	r.open(t, 1)
	pool := r.source.a.pool
	mustExec(t, pool, `ALTER TABLE sage.subscription_notice ADD CONSTRAINT reject_recovery
        CHECK (NOT (category='upgrade_readiness' AND closing AND NOT retired))`)
	if err := r.passCheck(t); err == nil || !strings.Contains(err.Error(), "reject_recovery") {
		t.Errorf("recovery write failure missing from review: %v", err)
	}
	if countFindingRows(t, pool, upgradeCategory, r.old.ObjectIdentifier, "open") != 1 {
		t.Fatal("resolution committed without its recovery notice")
	}
	checkNoticeCount(t, r.source, 0)
	r.routes(t, 1, 1)
	r.drain(t, 0)
	mustExec(t, pool, "ALTER TABLE sage.subscription_notice DROP CONSTRAINT reject_recovery")
	if err := r.passCheck(t); err != nil {
		t.Fatal(err)
	}
	checkNoticeCount(t, r.source, 0)
	r.routes(t, 1, 0)
	r.drain(t, 1)
	r.drain(t, 0)
	r.checkRecovery(t, r.sink.calls[1])
}

// CHECK-03. Two reviewers can close the same check before publication.
// Only the winner may leave a notice. Neither can touch another owner.
func TestUpgradeRecoveryConcurrentReview(t *testing.T) {
	r := newUpgradeDelivery(t, false)
	r.open(t, 1)
	ctx := t.Context()
	r.d.BindSubscriptionFindings(ctx, "orders", r.control)
	done := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		a := inventoryWriter(r.source.a.pool, 2000).a
		a.WithDispatcher(r.d)
		upgradeReview(a)
		a.eval.observeIdentities(upgradeCategory, r.old.ObjectIdentifier)
		go func() {
			<-start
			done <- a.resolveCleared(ctx, nil, map[string]bool{upgradeCategory: true})
		}()
	}
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Errorf("concurrent review: %v", err)
		}
	}
	checkNoticeCount(t, r.source, 1)
	r.routes(t, 1, 1)
	r.drain(t, 0)
	next, d := r.restart(t)
	r.d = d
	next.a.ResumeSubscriptionNotices(ctx)
	checkNoticeCount(t, next, 0)
	r.routes(t, 1, 0)
	r.drain(t, 1)
	r.drain(t, 0)
	r.checkRecovery(t, r.sink.calls[1])
}
