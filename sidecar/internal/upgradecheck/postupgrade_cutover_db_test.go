package upgradecheck

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// The small clocks model a cutover. The server version is always read live.
// TestCurrentMajorMonitorRetriesCancelledReadThenEvaluatesDaily covers concurrent calls.
func TestCutoverAtTargetWithoutDueFlag(t *testing.T) {
	d := newDB(t, "")
	now := at("2026-12-28")
	for _, major := range []int{d.major, d.major - 1, d.major + 1} {
		m := NewMonitor(d.pool, MonitorOptions{
			TargetMajor: major,
			Now:         func() time.Time { return now },
			Due:         func(int, time.Time) bool { return false },
		})
		for _, advance := range []time.Duration{0, time.Hour, 24 * time.Hour} {
			now = now.Add(advance)
			fs, observed, err := m.DetectObserved(d.ctx)
			retire := major <= d.major && advance != time.Hour
			ids, seen := observed[Category]
			if err != nil || len(fs) != 0 || seen != retire || len(ids) != 0 {
				t.Errorf("target %d at %s: retire=%t, observed %v, findings %v, err %v",
					major, now, retire, observed, fs, err)
			}
		}
	}
}

// The server provides the text catalog. The cutover is a recorded event,
// not a physical upgrade. Older targets must never plan work for a future event.
func TestCutoverStoredTextAddedAfterBrief(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, "INSERT INTO public.docs VALUES (1,'coffee')")
	_, b := truthTextBrief(t, d)
	if !b.CollationReindex.InventoryComplete || b.CollationReindex.StoredTotal != 0 {
		t.Fatalf("expected a clean initial inventory: %+v", b.CollationReindex)
	}
	d.exec(t, "SET lock_timeout='1s'", `ALTER TABLE public.docs ADD COLUMN keywords tsvector
        GENERATED ALWAYS AS (to_tsvector('simple',body)) STORED`)
	if d.major < 19 {
		verifySavedTextHandoff(t, d, b, "This server runs PostgreSQL "+strconv.Itoa(d.major))
		return
	}
	verifySavedTextHandoff(t, d, b, "public.docs.keywords")
	const matched = "SELECT count(*) FROM public.docs WHERE keywords @@ 'coffee'::tsquery"
	if n := countRows(t, d, matched); n != 1 {
		t.Errorf("the review changed the stored result, got %d", n)
	}
}

func TestCutoverInterruptedPlanBeyondFeed(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a",
		"CREATE TABLE public.untracked WITH (autovacuum_enabled=false) AS SELECT 1 AS k")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	down := errors.New("transport failed after proposal commit")
	store := interruptedProposal{changeplan.NewStore(d.pool), down}
	if _, err := newProducer(t, d, ev, store, nil).Tick(d.ctx); !errors.Is(err, down) ||
		postUpgradePlans(t, d) != 1 {
		t.Fatalf("expected a stored plan with an interrupted receipt, got %v", err)
	}
	for _, n := range []int{changefeed.MaxList, 0} {
		feed := fakeEvents{events: make([]changefeed.Event, n)}
		res, err := newProducer(t, d, feed, nil, nil).Tick(d.ctx)
		if err != nil || len(res.Planned) != 0 || postUpgradePlans(t, d) != 1 {
			t.Fatalf("feed length %d created extra work: %+v %v", n, res, err)
		}
		requireRemainingReview(t, d)
	}
}

// A table disappears from the next proposal after a failed write. No SQL from
// the discarded attempt should remain open. Never execute either proposal.
func TestCutoverFailedProposalLosesOneTable(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	down := errors.New("plan store offline")
	_, err := newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || postUpgradePlans(t, d) != 0 {
		t.Fatalf("expected rejected first proposal, got %v", err)
	}
	if n := openPostUpgradeFindings(t, d); n != 0 {
		t.Errorf("%d open SQL suggestions without a stored plan", n)
	}
	d.exec(t, "DROP TABLE public.orders")
	for range 2 {
		r, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil || len(r.Existing)+len(r.Planned) != 1 || postUpgradePlans(t, d) != 1 {
			t.Fatalf("expected one durable plan: %+v %v", r, err)
		}
		n := countRows(t, d, `SELECT count(*) FROM sage.findings f
            JOIN sage.plan_step s ON s.finding_id=f.id WHERE f.category='post_upgrade'
            AND f.status='open' AND f.recommended_sql='ANALYZE public.notes'
            AND f.recommended_sql=s.proposed_sql`)
		if n != 1 || openPostUpgradeFindings(t, d) != 1 {
			t.Errorf("want exactly one open linked finding, got %d of %d",
				n, openPostUpgradeFindings(t, d))
		}
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

// Pure boundary projection. Real read and filter coverage uses the producer tests above.
func TestCutoverCatalogCapBeforeStatsFilter(t *testing.T) {
	for _, dst := range []int{18, 19} {
		for _, n := range []int{0, maxLiveTables, maxLiveTables + 1} {
			t.Run(strconv.Itoa(dst)+"/"+strconv.Itoa(n), func(t *testing.T) {
				t.Parallel()
				in := postUpgradeInput{Database: "app", Tables: make([]LiveTable, n),
					Change: VersionChange{Old: 170001, New: dst * 10000}}
				d := buildPostUpgrade(in)
				work := strings.Join(d.Operator, " ")
				cut := strings.Contains(work, "more than "+strconv.Itoa(maxLiveTables)) &&
					strings.Contains(work, "remaining schemas")
				if cut != (n > maxLiveTables) || len(d.Plan.Steps) != 0 {
					t.Fatalf("tables=%d, %d steps: %s", n, len(d.Plan.Steps), work)
				}
			})
		}
	}
}
