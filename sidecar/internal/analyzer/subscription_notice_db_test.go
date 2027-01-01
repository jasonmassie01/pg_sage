package analyzer

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Use PostgreSQL for both state transitions and restarts. The fake is confined
// to the external dispatcher boundary. It never sends to a real channel.
func interruptSubscription(t *testing.T, v stagedInventory) {
	t.Helper()
	a := v.h.a
	ctx := context.Background()
	got, err := upsertFindingsObserved(ctx, a.pool, v.all, a.cycleEvidence(),
		a.eval.subscriptions)
	if err != nil || len(got.Opened) == 0 || len(got.Opened) != len(v.all) {
		t.Fatalf("no durable opening before process stop: %+v %v", got, err)
	}
	// End the process between commit and the dispatch at the next line of
	// persistFindings. A new Analyzer shares only the source database.
}

func TestSubscriptionNoticeCrash(t *testing.T) {
	h := newInventoryHistory(t)
	sub := signalCritical(t, 73)
	interruptSubscription(t, stageInventory(t, h, 1, sub))
	restarted := inventoryWriter(h.a.pool, 500)
	stageInventory(t, restarted, 2, sub).commit(t)
	stageInventory(t, restarted, 3, sub).commit(t)
	if restarted.d.count() != 1 {
		t.Fatalf("want one recovered opening, got %d", restarted.d.count())
	}
	assertNoticeSource(t, restarted, restarted.d.events[0])
	checkNoticeCount(t, h, 0)
}

func TestSubscriptionNoticeBurst(t *testing.T) {
	h := newInventoryHistory(t)
	a, b := signalSub(t, "a", 71, 0), signalSub(t, "b", 72, 0)
	stageInventory(t, h, 1, a, b).commit(t)
	a.ApplyErrorCount, b.ApplyErrorCount = i64(3), i64(7)
	interruptSubscription(t, stageInventory(t, h, 2, a, b))
	restarted := inventoryWriter(h.a.pool, 500)
	a.ApplyErrorCount, b.ApplyErrorCount = i64(4), i64(8)
	stageInventory(t, restarted, 3, a, b).commit(t)
	seen := map[string]bool{}
	for _, ev := range restarted.d.events {
		assertNoticeSource(t, restarted, ev)
		seen[fmt.Sprint(ev.Data["object"])] = true
	}
	if len(restarted.d.events) != 2 || !seen["subscription-oid:71"] || !seen["subscription-oid:72"] {
		t.Fatalf("burst was lost or duplicated: %v", seen)
	}
	checkNoticeCount(t, h, 0)
}

func assertNoticeSource(t *testing.T, h *signalHistory, e notify.Event) {
	t.Helper()
	var id, created string
	var at time.Time
	err := h.a.pool.QueryRow(context.Background(), `SELECT id::text, created_at
        FROM sage.findings WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		e.Data["category"], e.Data["object"]).Scan(&id, &at)
	created = at.UTC().Format(time.RFC3339Nano)
	if err != nil || e.Type != "finding_opened" || e.Data["database"] != "orders" ||
		e.Data["finding_id"] != id || e.Data["finding_created_at"] != created || e.Card == nil {
		t.Fatalf("wrong source generation: event=%+v id=%s time=%s err=%v", e, id, created, err)
	}
}

func checkNoticeCount(t *testing.T, h *signalHistory, want int) {
	t.Helper()
	var n int
	err := h.a.pool.QueryRow(context.Background(), `SELECT count(*) FROM sage.subscription_notice`).Scan(&n)
	if err != nil || n != want {
		t.Fatalf("notices=%d want %d: %v", n, want, err)
	}
}

// The normal dispatcher returns nil error even for a refused schedule.
type noticeRouter struct {
	reject bool
	seen   []notify.Event
}

func (*noticeRouter) AlertsFindings() bool { return true }

func (d *noticeRouter) Dispatch(ctx context.Context, ev notify.Event) error {
	_, _, err := d.SubmitWithOutcomes(ctx, ev)
	return err
}

func (d *noticeRouter) SubmitWithOutcomes(_ context.Context, e notify.Event) (
	notify.DispatchResult, []notify.ChannelOutcome, error) {
	d.seen = append(d.seen, e)
	var result notify.DispatchResult
	var outcomes []notify.ChannelOutcome
	for _, id := range []int{2, 9} {
		if e.SkipChannels[id] {
			continue
		}
		status := notify.OutcomeQueued
		if id == 9 && d.reject {
			status = notify.OutcomeRefused
			result.Refused++
		} else {
			result.Enqueued++
		}
		outcomes = append(outcomes, notify.ChannelOutcome{ChannelID: id, Status: status})
	}
	return result, outcomes, nil
}

func TestSubscriptionNoticePartial(t *testing.T) {
	h := newInventoryHistory(t)
	sub := signalCritical(t, 74)
	d := &noticeRouter{reject: true}
	h.a.WithDispatcher(d)
	v := stageInventory(t, h, 1, sub)
	err := h.a.finalizeCycle(context.Background(), v.all, v.cats)
	if len(d.seen) != 1 || err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("partial acceptance was silent: calls=%d err=%v", len(d.seen), err)
	}
	next := inventoryWriter(h.a.pool, 500)
	d2 := &noticeRouter{}
	next.a.WithDispatcher(d2)
	stageInventory(t, next, 2, sub).commit(t)
	stageInventory(t, next, 3, sub).commit(t)
	if len(d2.seen) != 1 || !d2.seen[0].SkipChannels[2] || d2.seen[0].SkipChannels[9] {
		t.Fatalf("wrong retry targets: %+v", d2.seen)
	}
	assertNoticeSource(t, next, d2.seen[0])
	checkNoticeCount(t, h, 0)
}

type noticeDown struct{}

func (*noticeDown) AlertsFindings() bool { return true }
func (*noticeDown) Dispatch(context.Context, notify.Event) error {
	return errors.New("isolated route unavailable")
}

func TestSubscriptionNoticeClosure(t *testing.T) {
	for _, retire := range []bool{false, true} {
		t.Run(strconv.FormatBool(retire), func(t *testing.T) {
			h := newInventoryHistory(t)
			s := signalSub(t, "orders", 75, 0)
			stageInventory(t, h, 1, s).commit(t)
			s.ApplyErrorCount = i64(2)
			stageInventory(t, h, 2, s).commit(t)
			if h.d.count() != 1 {
				t.Fatal("missing opening")
			}
			h.a.WithDispatcher(&noticeDown{})
			var v stagedInventory
			if retire {
				v = stageInventory(t, h, 3)
			} else {
				v = stageInventory(t, h, 3, s)
			}
			err := h.a.finalizeCycle(context.Background(), v.all, v.cats)
			if err == nil || !strings.Contains(err.Error(), "isolated route unavailable") {
				t.Errorf("close failure invisible: %v", err)
			}
			other := inventoryWriter(h.a.pool, 500)
			stageInventory(t, other, 4).commit(t)
			stageInventory(t, other, 5).commit(t)
			if other.d.count() != 1 {
				t.Fatalf("lost or doubled closure: %d", other.d.count())
			}
			e := other.d.events[0]
			if !e.Resolve || e.Type != "finding_resolved" ||
				(e.Data["resolution"] == "identity_retired") != retire ||
				e.Data["object"] != "subscription-oid:75" {
				t.Fatalf("wrong closure: %+v", e)
			}
			checkNoticeCount(t, h, 0)
		})
	}
}

func TestSubscriptionNoticeAtomic(t *testing.T) {
	h := newInventoryHistory(t)
	s := signalSub(t, "orders", 76, 1)
	stageInventory(t, h, 1, s).commit(t)
	mustExec(t, h.a.pool, `ALTER TABLE sage.subscription_notice
		ADD CONSTRAINT interrupt_notice CHECK (false) NOT VALID`)
	s.ApplyErrorCount = i64(5)
	v := stageInventory(t, h, 2, s)
	err := h.a.finalizeCycle(context.Background(), v.all, v.cats)
	if err == nil || !strings.Contains(err.Error(), "interrupt_notice") || h.d.count() != 0 {
		t.Fatalf("failure not propagated or paged early: err=%v sends=%d", err, h.d.count())
	}
	var n, previous int
	err = h.a.pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM sage.findings),
		apply_count FROM sage.subscription_observation WHERE subscription_oid=76`).Scan(&n, &previous)
	if err != nil || n != 0 || previous != 1 {
		t.Fatalf("partial effect: findings=%d baseline=%d err=%v", n, previous, err)
	}
	mustExec(t, h.a.pool, "ALTER TABLE sage.subscription_notice DROP CONSTRAINT interrupt_notice")
	stageInventory(t, h, 3, s).commit(t)
	if h.d.count() != 1 {
		t.Fatalf("missed retry: %d", h.d.count())
	}
	assertNoticeSource(t, h, h.d.events[0])
}
