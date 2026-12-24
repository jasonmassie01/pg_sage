package upgradecheck

import (
	"errors"
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// A different database name on this postmaster is still the monitored server.
// The provider is a fixture. Both databases and the receipt store are real.
// All callbacks here are serial. A separate receipt reaper suite covers competing workers.
// The same-major dry run tests identity rejection, never an actual upgrade.
func TestCurrentMajorRehearsalRefusesSiblingDatabaseAndClosesReceipt(t *testing.T) {
	d, other := currentMajorStore(t), newDB(t, "")
	base := testdb.SkipUnlessLive(t)
	f := rehearsalFixture{control: d, sourceMajor: d.major, target: d.major,
		store: clone.NewReceiptStore(d.pool), inner: &fixtureInner{dsn: dsnOf(t, base, other.name)}}
	up := &fixtureRehearser{}
	opts := f.options(t, f.receipting(t, d.ctx, 0), up)
	opts.Production = clone.PoolIdentity(d.pool)
	live := LiveRehearsalReceipt(f.store)
	var active int64
	opts.OnStep = func(s RehearsalReport) {
		if s.State == RehearsalCloned {
			if found, err := live(d.ctx, s.CloneID); err != nil || !found {
				t.Errorf("missing live clone receipt: found=%t error=%v", found, err)
			}
			active = s.ReceiptID
		}
	}
	r, err := Rehearse(d.ctx, opts)
	want := []string{RehearsalRequested, RehearsalCloned, RehearsalFailed, RehearsalDestroyed}
	if !errors.Is(err, clone.ErrTargetIsProduction) || !slices.Equal(stateNames(r), want) ||
		r.Error == "" || r.CleanupError != "" || r.ReceiptID <= 0 || active != r.ReceiptID ||
		!r.UpgradeAt.IsZero() || !r.AnalyzeAt.IsZero() || len(up.calls) != 0 {
		t.Fatalf("expected refusal before upgrade: steps=%v, receipt=%d, error=%v",
			stateNames(r), r.ReceiptID, err)
	}
	if ids := f.inner.destroyedIDs(); !slices.Equal(ids, []string{r.CloneID}) {
		t.Fatalf("destroyed %v, expected only %q", ids, r.CloneID)
	}
	if found, err := live(d.ctx, r.CloneID); err != nil || found {
		t.Fatalf("destroyed receipt still live: found=%t error=%v", found, err)
	}
	const sql = "SELECT count(*) FROM sage.clone_instances WHERE id=$1 AND status=$2"
	if n := countRows(t, d, sql, r.ReceiptID, clone.StatusDestroyed); n != 1 {
		t.Fatalf("expected one terminal receipt, got %d", n)
	}
}

// Historical reports survive server upgrades. A failure attaching a rehearsal
// must roll back the new brief as well, allowing a clean retry on the same store.
func TestCurrentMajorRehearsalStoreRollsBackFailedAttachment(t *testing.T) {
	d := currentMajorStore(t)
	b := sampleBrief(d.name, d.major)
	b.Source.Major = d.major - 1
	b.Hash = briefHash(b)
	r := sampleRehearsal(d.name)
	r.SourceMajor, r.TargetMajor = b.Source.Major, b.Target.Major
	d.exec(t, `CREATE FUNCTION public.reject_attachment() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN
            RAISE EXCEPTION 'fixture: no attachment permission' USING ERRCODE = '42501';
        END; $$`,
		`CREATE TRIGGER reject_attachment BEFORE UPDATE ON sage.upgrade_briefs
        FOR EACH ROW EXECUTE FUNCTION public.reject_attachment()`)
	got, err := StoreRehearsal(d.ctx, d.pool, b, r)
	if sqlState(err) != "42501" || got.Stored || got.ID != 0 || briefRows(t, d) != 0 {
		t.Fatalf("partial brief after failed attachment: %+v, error %v", got, err)
	}
	d.exec(t, "DROP TRIGGER reject_attachment ON sage.upgrade_briefs")
	got, err = StoreRehearsal(d.ctx, d.pool, b, r)
	if err != nil || !got.Stored || got.ID <= 0 || got.Rehearsal == nil || briefRows(t, d) != 1 {
		t.Fatalf("retry did not persist the rehearsal: %+v, error %v", got, err)
	}
	r.TargetMajor--
	r.PlansChanged = 0
	wrong, err := StoreRehearsal(d.ctx, d.pool, b, r)
	if !errors.Is(err, ErrInvalidRehearsal) || wrong.Stored || briefRows(t, d) != 1 {
		t.Fatalf("wrong-target update returned %+v, error %v", wrong, err)
	}
	if db, n := storedRehearsal(t, d, got.ID); db != d.name || n != 2 {
		t.Fatalf("original rehearsal overwritten: database=%q changed=%d", db, n)
	}
}
