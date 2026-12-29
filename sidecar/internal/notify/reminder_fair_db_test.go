package notify

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// Fail one channel read without affecting the real store or healthy recipient.
type isolatedReminderFault struct {
	RuleStore
	id    int
	slow  bool
	reads atomic.Int32
}

func (s *isolatedReminderFault) Channel(ctx context.Context, id int) (*Channel, error) {
	if id == s.id {
		s.reads.Add(1)
		if s.slow {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(3 * time.Second):
				return nil, errors.New("test lookup lacked deadline")
			}
		}
		return nil, errors.New("channel out of service")
	}
	return s.RuleStore.Channel(ctx, id)
}

func TestChannelReminderFairScan(t *testing.T) {
	for _, n := range []int{1, reminderScanLimit - 1, reminderScanLimit, 2*reminderScanLimit + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			d := o.dispatcher(t)
			sev := "warning"
			if n == reminderScanLimit {
				sev = "critical"
			}
			beginRecipient(t, o, d, sev)
			o.clock.Advance(4 * time.Hour)
			id := seedUnreadChannel(t, o, n)
			fault := &isolatedReminderFault{RuleStore: d.store, id: id, slow: n == 1}
			d.store = fault
			checkFairProgress(t, d, seq, fault, n)
			const q = `SELECT count(*) FROM sage.notification_state
				WHERE channel_id=$1 AND open AND reminders=0 AND last_sent_at=$2`
			want := o.clock.Now().Add(-8 * time.Hour)
			var count int
			if err := o.pool.QueryRow(t.Context(), q, id, want).Scan(&count); err != nil || count != n {
				t.Fatalf("unread reminders changed: %d/%d %v", count, n, err)
			}
		})
	}
}

func seedUnreadChannel(t *testing.T, o *outboxDB, n int) int {
	t.Helper()
	id := insertTestChannel(t, o.pool, "unread", "teams", nil, true)
	t.Cleanup(func() {
		const q = "DELETE FROM sage.notification_channels WHERE id=$1"
		if _, err := o.pool.Exec(context.Background(), q, id); err != nil {
			t.Error(err)
		}
	})
	const q = `INSERT INTO sage.notification_state
		(database,dedup_key,channel_id,open,severity,first_sent_at,last_sent_at,payload)
		SELECT 'cold', 'finding:cold:stale:'||i, $1, true, 'warning', $2, $2,
		       '{"type":"finding_opened"}' FROM generate_series(1,$3::integer) i`
	tag, err := o.pool.Exec(t.Context(), q, id, o.clock.Now().Add(-8*time.Hour), n)
	if err != nil || tag.RowsAffected() != int64(n) {
		t.Fatalf("seed %d unreadable states: %v %v", n, tag, err)
	}
	return id
}

func checkFairProgress(t *testing.T, d *Dispatcher, seq *statusSeq,
	fault *isolatedReminderFault, n int) {
	t.Helper()
	limit := n/reminderScanLimit + 2
	sent, repeats := 0, 0
	for i := 0; i < limit; i++ {
		before := fault.reads.Load()
		got, err := d.DrainOutbox(t.Context())
		if err != nil || got.Failed+got.Retried != 0 || fault.reads.Load()-before > 1 {
			t.Fatalf("unbounded scan %d: %+v %v", i, got, err)
		}
		sent += got.Sent
		repeats += got.Reminders
	}
	if hits, ok := seq.counts(); hits != 2 || ok != 2 || sent != 1 || repeats != 1 {
		t.Fatalf("healthy recipient: %d hits, %d accepted, %d sent, %d repeats", hits, ok, sent, repeats)
	}
}

// Two concurrent callers may read the same page. Atomic scheduling must
// deliver one reminder and the next scan must keep making progress.
func TestChannelReminderFairMemory(t *testing.T) {
	r := newOutboxRig(t, "", "")
	seq := &statusSeq{statuses: []int{200}}
	healthy := r.slackChannel(seq.server(t).URL, "finding_opened")
	id := r.store.AddChannel(Channel{Name: "unread", Type: "teams", Enabled: true})
	got, err := r.d.Submit(t.Context(), findingEvt("warning"))
	if err != nil || got.Enqueued != 1 || healthy == id {
		t.Fatalf("expected distinct channels and one trigger: %+v, %v", got, err)
	}
	checkQuietDrain(t, r.d, 1)
	r.clock.Advance(time.Hour)
	addOpenStates(r.store, id, 2*reminderScanLimit, "warning", stateT0.Add(-time.Hour))
	r.d.store = &isolatedReminderFault{RuleStore: r.d.store, id: id}
	count := make(chan int, 2)
	for range 2 {
		go func() {
			total := 0
			for range 4 {
				n, err := r.d.queueReminders(t.Context(), r.clock.Now())
				if err != nil {
					t.Error(err)
				}
				total += n
			}
			count <- total
		}()
	}
	if n := <-count + <-count; n != 1 {
		t.Fatalf("concurrent queues made %d healthy reminders, want one", n)
	}
	checkQuietDrain(t, r.d, 1)
	checkQuietDrain(t, r.d, 0)
	if hits, ok := seq.counts(); hits != 2 || ok != 2 {
		t.Fatalf("unexpected deliveries %d/%d", hits, ok)
	}
}
