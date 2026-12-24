package briefing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/notify"
)

// These exercise the scheduled worker and actual PostgreSQL records. The only
// registered sender is an in-process recorder. No endpoints are configured.
type digestSink struct {
	events []notify.Event
	fail   bool
}

func (*digestSink) Type() string { return "webhook" }

func (s *digestSink) Send(_ context.Context, _ notify.Channel, event notify.Event) error {
	s.events = append(s.events, event)
	if s.fail {
		return errors.New("HTTP 503 from https://sink.invalid/hidden-route")
	}
	return nil
}

func scheduledSink(t *testing.T, p *pgxpool.Pool, s *digestSink) *Worker {
	t.Helper()
	var id int
	err := p.QueryRow(t.Context(), `INSERT INTO sage.notification_channels (name,type)
		VALUES ('review-sink','webhook') RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := notify.SeedClassRules(t.Context(), p, id); err != nil || n != 2 {
		t.Fatalf("seeded %d class rules, expected page and digest, err %v", n, err)
	}
	store := notify.NewPoolStore(p, nil)
	dispatcher := notify.NewDispatcherWithStore(store, noopLog)
	dispatcher.RegisterSender(s)
	return digestWorker(p, dispatcherNotifier{d: dispatcher, s: store}, true, 0)
}

func digestAction(t *testing.T, p *pgxpool.Pool, at time.Time, state string, minutes int) int64 {
	t.Helper()
	var id int64
	err := p.QueryRow(t.Context(), `INSERT INTO sage.action_log
		(action_type,executed_at,outcome,toil_minutes_saved,sql_executed,rollback_sql)
		VALUES ('create_index',$1,$2,$3,'CREATE INDEX private_idx ON t(a)',
		        'DROP INDEX private_idx') RETURNING id`, at, state, minutes).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func digestJudgment(t *testing.T, p *pgxpool.Pool, id int64, at time.Time, verdict string) {
	t.Helper()
	after := 75
	if verdict == "improved" {
		after = 25
	}
	mustExec(t, p, `INSERT INTO sage.action_outcome (action_log_id,action_class,
		predicted,prediction_method,verdict,observed,decided_at,reason) VALUES
		($1,'index_create','{}','none',$2,
		jsonb_build_object('metric','blocks_per_call','before',50,'after',$4::int),
		$3,'never-spill-this')`, id, verdict, at, after)
}

func TestDigestDecisionLateRegression(t *testing.T) {
	p := digestDB(t)
	sink := &digestSink{fail: true}
	w := scheduledSink(t, p, sink)
	start := time.Now().UTC().Add(-time.Hour)
	w.markRanAt(start)
	id := digestAction(t, p, start.Add(-time.Hour), "rollback_failed", 75)
	digestJudgment(t, p, id, start.Add(5*time.Minute), "regressed")
	mustExec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`,
		start.Add(8*time.Minute), id)
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := latestDigest(t, p)
	if len(sink.events) != 1 {
		t.Fatalf("late regression on action %d got %d attempts, status %v", id,
			len(sink.events), got.delivery)
	}
	assertLateMessage(t, sink.events[0], id)
	if got.digest.Counts.Changes != 0 || got.digest.Counts.SavedHours != 0 {
		t.Fatalf("an old action was counted again: %+v", got.digest.Counts)
	}
	row := got.delivery["review-sink"]
	if row.Status != DeliveryError || !strings.Contains(row.Error, "503") ||
		strings.Contains(row.Error, "hidden-route") {
		t.Fatalf("delivery failure was lost or not redacted: %+v", row)
	}
	var n int
	err := p.QueryRow(t.Context(), `SELECT count(*) FROM sage.notification_log
		WHERE event='digest_ready' AND status='error' AND error LIKE '%503%'`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("expected a single failed send in the log, got %d, err %v", n, err)
	}
}

func assertLateMessage(t *testing.T, evt notify.Event, id int64) {
	t.Helper()
	body := strings.ToLower(evt.Body)
	for _, want := range []string{"earlier", "regress", "rollback failed",
		fmt.Sprintf("#%d", id), "review"} {
		if !strings.Contains(body, want) {
			t.Errorf("digest omits %q: %s", want, body)
		}
	}
	if !strings.Contains(strings.ToLower(evt.Subject), "regress") ||
		strings.Contains(body, "nothing changed") || strings.Contains(body, "private_idx") ||
		strings.Contains(body, "never-spill-this") {
		t.Fatalf("incorrect or unsafe digest: %q %q", evt.Subject, body)
	}
}

func TestDigestDecisionNetHoursAndRisk(t *testing.T) {
	p := digestDB(t)
	sink := &digestSink{}
	w := scheduledSink(t, p, sink)
	w.live.Load().cfg.DBAHourRateUSD = 100
	at := time.Now().UTC().Add(-45 * time.Minute)
	improved := digestAction(t, p, at, "success", 30)
	digestJudgment(t, p, improved, at.Add(time.Minute), "improved")
	reversed := digestAction(t, p, at, "rolled_back", 90)
	harm := digestAction(t, p, at, "rollback_failed", 60)
	digestJudgment(t, p, harm, at.Add(time.Minute), "regressed")
	mustExec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id IN ($2,$3)`,
		at.Add(2*time.Minute), reversed, harm)
	digestAction(t, p, at, "monitoring", 45)
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := latestDigest(t, p)
	c := got.digest.Counts
	if c.Changes != 4 || c.Reverted != 1 || c.SavedHours != 0.5 ||
		c.SavedDollars == nil || *c.SavedDollars != 50 {
		t.Errorf("wanted four visible changes with one retained credit, got %+v", c)
	}
	if len(sink.events) != 1 || got.delivery["review-sink"].Status != DeliverySent {
		t.Fatalf("lost delivery state: %d events, %+v", len(sink.events), got.delivery)
	}
	if !strings.Contains(strings.ToLower(sink.events[0].Subject), "regress") ||
		!strings.Contains(strings.ToLower(sink.events[0].Body), "rollback failed") {
		t.Errorf("positive summary concealed a failed recovery: %s", sink.events[0].Body)
	}
}

func TestDigestDecisionGateAndUnknownInbox(t *testing.T) {
	for _, mode := range []string{"gate", "partial"} {
		t.Run(mode, func(t *testing.T) {
			p := digestDB(t)
			n := &recordingNotifier{result: sentTo("test-only")}
			w := digestWorker(p, n, true, 0)
			want := "incomplete"
			if mode == "gate" {
				want = "grant revoked"
				w.WithGateNotes(func(context.Context, time.Time, time.Time) ([]string, error) {
					return []string{"Grant revoked"}, nil
				})
			} else {
				w.WithInboxCounter(func(context.Context, string) (InboxCounts, error) {
					return InboxCounts{LowerBound: true}, nil
				})
			}
			for range 2 {
				if err := w.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if events := n.sent(); len(events) != 1 ||
				!strings.Contains(strings.ToLower(events[0].Body), want) ||
				strings.Contains(events[0].Body, "Nothing changed") ||
				strings.Contains(events[0].Subject, "Nothing changed") {
				t.Errorf("wanted one %s warning and deduplication, got %+v", mode, events)
			}
			if got := latestDigest(t, p); got.delivery["digest"].Status != DeliverySuppressed {
				t.Fatalf("repeated snapshot should not dispatch: %+v", got.delivery)
			}
		})
	}
}
