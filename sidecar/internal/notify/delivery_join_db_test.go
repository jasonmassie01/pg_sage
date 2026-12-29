package notify

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// The ordinary producer can downgrade a new crossing to info until saturation
// clears. Escalating that unseen opening cannot cancel an earlier recovery.
func TestDeliveryJoinOrdinaryEscalation(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			f := leaseCatalog(t, backend)
			f.clock.now = time.Date(2026, 12, 23, 21, 30, 0, 0, time.UTC)
			setReturnQuietRepeats(t, f, 0, 0)
			first := ordinaryJoinOpening("first", "warning")
			f.submit(t, first)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			f.clock.Advance(35 * time.Minute)
			recovery := currentReturnClose(first)
			recovery.Subject = "First crossing cleared"
			f.submit(t, recovery)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(10 * time.Minute)
			f.submit(t, ordinaryJoinOpening("saturated", "info"))
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(15 * time.Minute)
			next := ordinaryJoinOpening("second", "warning")
			f.submit(t, next)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(15 * time.Minute)
			got, err := f.d.Submit(t.Context(), currentReturnClose(next))
			if err != nil || got != (DispatchResult{Suppressed: 1}) {
				t.Fatalf("withdraw unseen crossing: %+v, %v", got, err)
			}
			joinMorningRecovery(t, f, recovery)
		})
	}
}

func ordinaryJoinOpening(title, severity string) Event {
	return FindingOpenedEvent(title, "", "orders", "table_bloat", "public.t", severity)
}

func joinMorningRecovery(t *testing.T, f *subscriptionCatalog, want Event) {
	t.Helper()
	due := time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
	f.clock.Advance(due.Sub(f.clock.Now()) - time.Second)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	checkJoinRecovery(t, f, want)
	f.clock.Advance(time.Hour)
	requireReturnDrain(t, f, DrainResult{}, 2)
}

func checkJoinRecovery(t *testing.T, f *subscriptionCatalog, want Event) {
	t.Helper()
	got := f.sink.calls[1].Event
	if want.Data["resolution"] == IdentityRetired {
		want.Subject = "Retired alert for " + want.Data["object"].(string)
	}
	if got.Type != "finding_resolved" || !got.Resolve || got.DedupKey != want.DedupKey ||
		got.Data["resolution"] != want.Data["resolution"] ||
		got.Subject != want.Subject || got.Data["finding_id"] != want.Data["finding_id"] ||
		got.Data["finding_created_at"] != want.Data["finding_created_at"] {
		t.Fatalf("wrong recipient recovery: %+v, wanted %+v", got, want)
	}
}

// Only the PostgreSQL backend reclaims leases. Local capture deliberately
// delays the old worker before or during lookup, before its first send.
func TestDeliveryJoinOrdinaryReceiver(t *testing.T) {
	checkJoinReceiver(t, false)
}

func TestDeliveryJoinUpgradeReceiver(t *testing.T) {
	checkJoinReceiver(t, true)
}

func checkJoinReceiver(t *testing.T, upgrade bool) {
	t.Helper()
	for _, mode := range []string{"send", "lookup", "inside_send", "inside_lookup", "live"} {
		t.Run(mode, func(t *testing.T) {
			f := leaseCatalog(t, "postgres")
			e := ordinaryJoinOpening("bloat", "warning")
			recovery := currentReturnClose(e)
			if upgrade {
				e, recovery = joinUpgrade(t, f)
			}
			f.submit(t, e)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			if upgrade {
				resolveJoinUpgrade(t, f, e)
			}
			f.submit(t, recovery)
			row := claimReturnOpening(t, f)
			if row.Event != "finding_resolved" || row.DedupKey != recovery.DedupKey {
				t.Fatalf("wrong claim: %q %q", row.Event, row.DedupKey)
			}
			if mode == "live" {
				got := failReturnLookup(t, f.d, row, f.clock.Now(), errors.New("temporary"))
				if got != "pending" {
					t.Fatalf("live receiver failed without retry: %q", got)
				}
				f.clock.Advance(29 * time.Second)
				requireReturnDrain(t, f, DrainResult{}, 1)
				f.clock.Advance(time.Second)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			} else {
				resumeOldCloser(t, f, row, mode)
			}
			checkReturnRows(t, f, row, "sent", 1)
			checkJoinRecovery(t, f, recovery)
			f.clock.Advance(time.Minute)
			requireReturnDrain(t, f, DrainResult{}, 2)
		})
	}
}

func TestDeliveryJoinPausedUpgrade(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			f := leaseCatalog(t, backend)
			f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
			setReturnQuietRepeats(t, f, 0, 0)
			first, retirement := joinUpgrade(t, f)
			f.submit(t, first)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			f.clock.Advance(21 * time.Minute)
			resolveJoinUpgrade(t, f, first)
			f.submit(t, retirement)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(4 * time.Minute)
			next, closed := joinUpgrade(t, f)
			if next.Data["finding_created_at"] == first.Data["finding_created_at"] ||
				next.DedupKey != first.DedupKey {
				t.Fatal("expected different creation stamps on a shared upgrade check")
			}
			f.submit(t, next)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(5 * time.Minute)
			enableJoinChannel(t, f, false)
			resolveJoinUpgrade(t, f, next)
			submitQuietRetirement(t, f.d, closed)
			requireReturnDrain(t, f, DrainResult{}, 1)
			enableJoinChannel(t, f, true)
			joinMorningRecovery(t, f, retirement)
		})
	}
}

func enableJoinChannel(t *testing.T, f *subscriptionCatalog, enabled bool) {
	t.Helper()
	ch := f.sink.calls[0].Channel
	if m, ok := f.d.outbox.(*MemoryStore); ok {
		ch.Enabled = enabled
		m.AddChannel(ch)
		return
	}
	tag, err := f.db.Exec(t.Context(),
		"UPDATE sage.notification_channels SET enabled=$1 WHERE id=$2", enabled, ch.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change capture channel: %v, %v", tag, err)
	}
}

// Use a real stamped upgrade finding in the same disposable source. No
// external upgrade or transport is needed to exercise the alias route.
func joinUpgrade(t *testing.T, f *subscriptionCatalog) (Event, Event) {
	t.Helper()
	opening, retirement := upgradePair("U4")
	const insert = `INSERT INTO sage.findings
		(category,severity,object_type,object_identifier,title,detail)
		VALUES ('upgrade_readiness','warning','database',$1,'local upgrade','{}')
		RETURNING id,created_at`
	var id int64
	var created time.Time
	err := f.db.QueryRow(t.Context(), insert, opening.Data["object"]).Scan(&id, &created)
	if err != nil || id < 1 || created.IsZero() {
		t.Fatalf("seed stamped upgrade: %d %v %v", id, created, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		const remove = "DELETE FROM sage.findings WHERE id=$1 AND category='upgrade_readiness'"
		if _, err := f.db.Exec(ctx, remove, id); err != nil {
			t.Errorf("remove local upgrade: %v", err)
		}
	})
	for _, e := range []Event{opening, retirement} {
		e.Data["finding_id"] = strconv.FormatInt(id, 10)
		e.Data["finding_created_at"] = created.UTC().Format(time.RFC3339Nano)
	}
	return opening, retirement
}

func resolveJoinUpgrade(t *testing.T, f *subscriptionCatalog, e Event) {
	t.Helper()
	const finish = `UPDATE sage.findings SET status='resolved',resolved_at=now()
		WHERE id::text=$1 AND category='upgrade_readiness' AND status='open'`
	tag, err := f.db.Exec(t.Context(), finish, e.Data["finding_id"])
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("resolve local upgrade: %v, %v", tag, err)
	}
}
