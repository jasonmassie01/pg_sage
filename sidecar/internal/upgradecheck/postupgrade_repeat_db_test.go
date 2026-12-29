package upgradecheck

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// The legacy producer made its suggestions visible before a plan existed.
// Repeat the same destination with reordered timestamps and with an
// existing queue decision. The original concurrency test covers live writers.
func TestCutoverRepeatedDestination(t *testing.T) {
	for _, mode := range []string{"reordered", "prior queue"} {
		t.Run(mode, func(t *testing.T) {
			d := postUpgradeFixture(t)
			d.exec(t, "DROP INDEX public.notes_a")
			id := d.upgradeEventID()
			ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
			down := errors.New("plan offline")
			_, err := newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
			if !errors.Is(err, down) || postUpgradePlans(t, d) != 0 {
				t.Fatalf("expected interrupted plan: %v", err)
			}
			d.exec(t, `UPDATE sage.findings SET status='open',
                recommended_sql='ANALYZE '||(detail->>'table')
                WHERE category='post_upgrade' AND status='pending_proposal'`)
			if mode == "reordered" {
				next := versionEventOf(strings.Replace(id, "03:04", "03:09", 1))
				ev.events = append([]changefeed.Event{next}, ev.events...)
			} else {
				d.exec(t, `INSERT INTO sage.action_queue(finding_id,proposed_sql,action_risk)
                    SELECT id,recommended_sql,'low' FROM sage.findings
                    WHERE category='post_upgrade' AND detail->>'table'='public.orders'`)
			}
			checkRepeatedDestination(t, d, ev, mode)
		})
	}
}

func checkRepeatedDestination(t *testing.T, d liveDB, ev fakeEvents, mode string) {
	t.Helper()
	for range 2 {
		r, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil {
			t.Fatalf("stuck on %s: %+v %v", mode, r, err)
		}
		if mode == "reordered" {
			if postUpgradePlans(t, d) != 1 || openPostUpgradeFindings(t, d) != 2 {
				t.Fatal("reordered events did not produce two steps from one plan")
			}
			continue
		}
		const prior = `SELECT count(*) FROM sage.findings f JOIN sage.action_queue q
            ON q.finding_id=f.id WHERE f.status='open' AND q.status='pending'
            AND q.proposed_sql=f.recommended_sql AND f.detail->>'table'='public.orders'`
		const dup = `SELECT count(*) FROM sage.plan_step s JOIN sage.findings f
            ON s.finding_id=f.id WHERE f.detail->>'table'='public.orders'`
		if countRows(t, d, prior) != 1 || countRows(t, d, dup) != 0 {
			t.Error("duplicate suggestion for a table already in the queue")
		}
		if len(r.Planned)+len(r.Existing)+len(r.Operator)+len(r.Skipped) == 0 {
			t.Error("no visible next step")
		}
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

func TestCutoverIndependentWorkVisible(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	limited := newProducer(t, d, ev, nil, nil)
	limited.opts.MaxTableBytes = 1
	if _, err := limited.Tick(d.ctx); err != nil || postUpgradePlans(t, d) != 0 {
		t.Fatalf("seed original size exclusions: %v", err)
	}
	d.exec(t, "CREATE TABLE public.untracked WITH (autovacuum_enabled=false) AS SELECT 1 AS id")
	down := errors.New("plan offline")
	_, err := newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || postUpgradePlans(t, d) != 0 {
		t.Fatalf("expected interrupted plan: %v", err)
	}
	for range 2 {
		if _, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx); err != nil {
			t.Fatal(err)
		}
		const text = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
            AND status='open' AND detail->>'planned_steps'='0'
            AND detail->>'work' LIKE '%public.untracked%'
            AND detail->>'work' LIKE '%public.notes%'
            AND (recommendation LIKE '%public.untracked%'
              OR recommendation LIKE '%more items%')`
		if countRows(t, d, text) != 1 {
			t.Error("display hides work preserved only in raw JSON")
		}
	}
}
