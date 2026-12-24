package briefing

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Real PostgreSQL fixtures only. Rule delivery uses the in-process sender below.
func TestDigestReplayAdjacentWindows(t *testing.T) {
	p := digestDB(t)
	w := digestWorker(p, nil, true, 0)
	at := time.Now().UTC().Truncate(time.Second).Add(-4 * time.Hour)
	end := at.Add(2 * time.Hour)
	reversed := digestAction(t, p, at, "rolled_back", 75)
	digestJudgment(t, p, reversed, at.Add(time.Minute), "regressed")
	mustExec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`, end, reversed)
	good := digestAction(t, p, at, "success", 30)
	digestJudgment(t, p, good, end.Add(-time.Microsecond), "improved")
	later := digestAction(t, p, end, "success", 36)
	digestJudgment(t, p, later, end.Add(time.Minute), "improved")

	first := w.buildDigest(t.Context(), Window{Start: at.Add(time.Hour), End: end}, false)
	c := first.Counts
	if c.Earlier != 2 || c.Regressed != 1 || c.RecoveryReview != 0 || c.SavedHours != 0 ||
		c.Changes != 1 || c.Verified != 0 || c.Reverted != 0 || c.Pending != 1 {
		t.Fatalf("incorrect attribution across the cutoff: %+v", c)
	}
	for _, want := range []string{fmt.Sprintf("#%d Add an index: regressed, rolled back", reversed),
		fmt.Sprintf("#%d Add an index: improved. Current credit: 0.5 DBA hours", good),
		fmt.Sprintf("#%d Add an index: pending", later)} {
		if !strings.Contains(first.Text(), want) {
			t.Errorf("missing %q in %s", want, first.Text())
		}
	}
	next := end.Add(20 * time.Minute)
	second := w.buildDigest(t.Context(), Window{Start: end, End: next}, false)
	want := fmt.Sprintf("#%d Add an index: improved. Current credit: 0.6 DBA hours", later)
	if second.Counts.Earlier != 1 || second.Counts.Changes != 0 || second.Counts.Regressed != 0 ||
		second.Counts.SavedHours != 0 || !strings.Contains(second.Text(), want) {
		t.Fatalf("expected exactly one update at next run: %s", second.Text())
	}
	third := w.buildDigest(t.Context(), Window{Start: next, End: next.Add(time.Hour)}, false)
	if !third.Empty() || strings.Contains(third.Text(), "Current credit") {
		t.Fatalf("duplicate work on quiet third run: %s", third.Text())
	}
}

func TestDigestReplayPartialRollup(t *testing.T) {
	east, west := digestDB(t), digestDB(t)
	n := &recordingNotifier{result: sentTo("team")}
	a := digestWorker(east, n, true, 1).WithDatabaseName("east")
	b := digestWorker(west, n, true, 0).WithDatabaseName("west")
	b.WithInboxCounter(func(context.Context, string) (InboxCounts, error) {
		return InboxCounts{Total: 2, LowerBound: true}, nil
	})
	at := time.Now().UTC().Add(-3 * time.Hour)
	for _, w := range []*Worker{a, b} {
		w.markRanAt(at.Add(time.Hour))
	}
	x := digestAction(t, east, at, "rollback_failed", 35)
	y := digestAction(t, west, at, "success", 24)
	if x != y {
		t.Fatalf("fixture did not produce colliding action numbers %d %d", x, y)
	}
	digestJudgment(t, east, x, at.Add(2*time.Hour), "regressed")
	mustExec(t, east, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`,
		at.Add(125*time.Minute), x)
	digestJudgment(t, west, y, at.Add(2*time.Hour), "improved")
	report := RunRollup(t.Context(), []*Worker{b, a}, time.Now().Add(48*time.Hour))
	if strings.Join(report.Covered, ",") != "east,west" || len(n.sent()) != 1 ||
		report.Delivery["team"].Status != DeliverySent {
		t.Fatalf("expected one shared receipt, got %+v and %d attempts", report, len(n.sent()))
	}
	checkRollupMessage(t, n.sent()[0], x)
	e, w := latestDigest(t, east), latestDigest(t, west)
	if e.digest.Counts.Regressed != 1 || e.digest.Counts.Incomplete ||
		w.digest.Counts.Regressed != 0 || !w.digest.Counts.Incomplete ||
		e.delivery["team"].Status != DeliverySent || w.delivery["team"].Status != DeliverySent {
		t.Fatalf("cross-database leakage: %+v %+v", e.digest.Counts, w.digest.Counts)
	}
}

func checkRollupMessage(t *testing.T, evt notify.Event, id int64) {
	t.Helper()
	for _, want := range []string{"incomplete", "1 regressed", "at least 3 need you"} {
		if !strings.Contains(strings.ToLower(evt.Subject), want) {
			t.Errorf("roll-up subject lacks %q: %q", want, evt.Subject)
		}
	}
	e, w, ok := strings.Cut(evt.Body, "## west")
	key := fmt.Sprintf("#%d ", id)
	if !ok || !strings.Contains(e, "## east") || !strings.Contains(e, "Rollback failed") ||
		strings.Contains(e, "Current credit") || strings.Contains(w, "Rollback failed") ||
		!strings.Contains(w, "0.4 DBA hours") ||
		strings.Count(e, key) != 1 || strings.Count(w, key) != 1 ||
		strings.Contains(evt.Body, "private_idx") || strings.Contains(evt.Body, "never-spill-this") {
		t.Fatalf("lost or mixed up a database's evidence: %s", evt.Body)
	}
}

type replaySink struct {
	mu       sync.Mutex
	channels []string
}

func (*replaySink) Type() string { return "webhook" }

func (s *replaySink) Send(_ context.Context, ch notify.Channel, _ notify.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels = append(s.channels, ch.Name)
	return nil
}

func TestDigestReplayLeaderAndSelection(t *testing.T) {
	p := digestDB(t)
	mustExec(t, p, `INSERT INTO sage.notification_channels (name,type)
		VALUES ('unselected','webhook'),('chosen','webhook')`)
	mustExec(t, p, `INSERT INTO sage.notification_rules
		(channel_id,event,delivery_class,enabled,min_severity)
		SELECT id,'class:digest','digest',true,'info' FROM sage.notification_channels
		WHERE name='chosen'`)
	sink := &replaySink{}
	store := notify.NewPoolStore(p, nil)
	dispatcher := notify.NewDispatcherWithStore(store, noopLog)
	dispatcher.RegisterSender(sink)
	n := dispatcherNotifier{d: dispatcher, s: store}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		w := digestWorker(p, n, true, 2)
		w.loadLastRun()
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := w.Run(t.Context()); err != nil {
				t.Errorf("leader: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if err := digestWorker(p, n, true, 2).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sink.channels, ","); got != "chosen" {
		t.Fatalf("expected one send to the selected channel, got %q", got)
	}
	var total, sent, held, attempts, rules int
	err := p.QueryRow(t.Context(), `SELECT count(*),
		count(*) FILTER (WHERE delivery_status->'chosen'->>'status'='sent'),
		count(*) FILTER (WHERE delivery_status->'digest'->>'status'='suppressed_unchanged'),
		(SELECT count(*) FROM sage.notification_log WHERE event='digest_ready'),
		(SELECT count(*) FROM sage.notification_rules)
		FROM sage.briefings`).Scan(&total, &sent, &held, &attempts, &rules)
	if err != nil || total != 3 || sent != 1 || held != 2 || attempts != 1 || rules != 1 {
		t.Fatalf("total %d sent %d suppressed %d logged %d rules %d err %v",
			total, sent, held, attempts, rules, err)
	}
}
