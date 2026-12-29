package upgradecheck

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The statistics phase must verify each table separately before rebuilding
// any dependent index. Use the real outcome store across engine restarts.
type upgradeEngine struct {
	d      liveDB
	engine *changeplan.Engine
	store  *changeplan.Store
	manual *executor.Executor
}

func newUpgradeEngine(t *testing.T, d liveDB) *upgradeEngine {
	t.Helper()
	return interceptedUpgrade(t, d, nil)
}

func interceptedUpgrade(t *testing.T, d liveDB, afterClaim func()) *upgradeEngine {
	t.Helper()
	return upgradeWorker(t, d, "sidecar-1", afterClaim)
}

func upgradeWorker(t *testing.T, d liveDB, owner string, afterClaim func()) *upgradeEngine {
	t.Helper()
	if err := schema.MigrateConfigSchema(d.ctx, d.pool); err != nil {
		t.Fatalf("config schema: %v", err)
	}
	t.Cleanup(func() { reportUpgradeProof(t, d) })
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	cfg.Safety.DDLTimeoutSeconds = 60
	cfg.Verify.WindowMinutes = 5
	ex := executor.New(d.pool, cfg, time.Time{}, func(string, string, ...any) {})
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	ex.EnableStandingPolicyDocument(doc, nil)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = ex.Shutdown(c)
	})
	dbNow := func() time.Time {
		var now time.Time
		if err := d.pool.QueryRow(d.ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Errorf("read the database clock: %v", err)
		}
		return now
	}
	engine, err := changeplan.NewEngine(changeplan.EngineConfig{Pool: d.pool, Executor: ex,
		Waits: ex.VerificationWaits(), Verdicts: changeplan.NewDBVerdicts(d.pool),
		Now: dbNow, Owner: owner, Database: d.name})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	runner := engine.Runner(dispatchProbe{ex, afterClaim})
	if err := ex.AddApprovedActionRunner("plans",
		[]string{executor.PlanStepIdentityPrefix}, runner); err != nil {
		t.Fatalf("register the plan runner: %v", err)
	}
	return &upgradeEngine{d: d, engine: engine, store: changeplan.NewStore(d.pool), manual: ex}
}

func (u *upgradeEngine) ticks(t *testing.T, n int) {
	t.Helper()
	for range n {
		if err := u.engine.Tick(u.d.ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
}

func (u *upgradeEngine) plan(t *testing.T, id int64) changeplan.Plan {
	t.Helper()
	p, err := u.store.Get(u.d.ctx, id)
	if err != nil {
		t.Fatalf("read plan %d: %v", id, err)
	}
	return p
}

// judge records verdict for the plan's judging step, as the verifier does.
func (u *upgradeEngine) judge(t *testing.T, id int64, verdict string) {
	t.Helper()
	for _, s := range u.plan(t, id).Steps {
		if s.Runtime.State == changeplan.StateJudging {
			o := verify.Outcome{ActionLogID: *s.Runtime.ActionLogID, Verdict: verdict,
				Reason: "test verdict"}
			if err := verify.NewOutcomeStore(u.d.pool).RecordVerdict(u.d.ctx, o); err != nil {
				t.Fatalf("record the verdict: %v", err)
			}
			return
		}
	}
	t.Fatalf("plan %d has no judging step: %+v", id, u.plan(t, id).Steps)
}

func analyzed(t *testing.T, d liveDB, table string) bool {
	t.Helper()
	var at *time.Time
	if err := d.pool.QueryRow(d.ctx, `SELECT last_analyze FROM pg_stat_user_tables
		WHERE relid = to_regclass($1)`, table).Scan(&at); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return at != nil
}

func filenode(t *testing.T, d liveDB, index string) int64 {
	t.Helper()
	var n int64
	if err := d.pool.QueryRow(d.ctx, `SELECT pg_relation_filenode(to_regclass($1))::bigint`,
		index).Scan(&n); err != nil {
		t.Fatalf("read %s: %v", index, err)
	}
	return n
}

func TestPostUpgradeDB_ProposedApprovedStepOneVerifiedThenStepTwo(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 {
		t.Fatalf("Tick = %+v, %v", res, err)
	}
	id := res.Planned[0]
	p := u.plan(t, id)
	u.ticks(t, 2) // a proposed plan does not run
	if analyzed(t, d, "public.notes") || analyzed(t, d, "public.orders") ||
		u.plan(t, id).Status != changeplan.StatusProposed {
		t.Fatal("a proposed plan ran before its approval")
	}
	if _, err := u.store.Approve(d.ctx, id, p.PlanHash, 7); err != nil {
		t.Fatalf("approve: %v", err)
	}
	before := filenode(t, d, "public.notes_a")
	u.ticks(t, 1)
	if !analyzed(t, d, "public.notes") || analyzed(t, d, "public.orders") ||
		filenode(t, d, "public.notes_a") != before {
		t.Fatalf("first tick must touch only notes: %+v", u.plan(t, id).Steps)
	}
	// A new engine must recover from durable receipts, without repeating step one.
	u = newUpgradeEngine(t, d)
	u.awaitReindex(t, id, before)
	u.assertStepTwoAfterStepOne(t, id)
	u.judge(t, id, "improved")
	u.ticks(t, 3)
	got := u.plan(t, id)
	if got.Status != changeplan.StatusCompleted ||
		got.Steps[0].Runtime.State != changeplan.StateKept ||
		got.Steps[1].Runtime.State != changeplan.StateKept ||
		got.Steps[2].Runtime.State != changeplan.StateKept {
		t.Fatalf("plan %s steps %+v, want all actions kept", got.Status, got.Steps)
	}
	u.ticks(t, 2)
	requireAnalyzeCount(t, d, "public.notes", 1)
	requireAnalyzeCount(t, d, "public.orders", 1)
}

// After pg_upgrade the rows-modified counters start at zero, so the
// executor's ANALYZE verdict is insufficient evidence (inconclusive): the
// ANALYZE step is kept and the plan moves on to the reindex.
func TestPostUpgradeDB_AnalyzeWithResetCountersIsKeptAndThePlanMovesOn(t *testing.T) {
	d := postUpgradeFixture(t)
	waitModified(t, d, "public.notes", 500)
	u := newUpgradeEngine(t, d)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 {
		t.Fatalf("Tick = %+v, %v", res, err)
	}
	id := res.Planned[0]
	// A measured table on PG18+ needs no proposal. Reset after planning to
	// exercise the executor's response to the same zero counters on every major.
	d.exec(t, "ANALYZE public.notes, public.orders")
	waitModifiedAtMost(t, d, "public.notes", 0)
	if _, err := u.store.Approve(d.ctx, id, u.plan(t, id).PlanHash, 7); err != nil {
		t.Fatalf("approve: %v", err)
	}
	before := filenode(t, d, "public.notes_a")
	u.awaitReindex(t, id, before)
	got := u.plan(t, id)
	for _, s := range got.Steps[:2] {
		if s.Runtime.State != changeplan.StateKept ||
			s.Runtime.Verdict != changeplan.OutcomeInconclusive {
			t.Fatalf("reset counters on step %d: %+v, want kept and inconclusive", s.Ordinal, s.Runtime)
		}
	}
	requireAnalyzeCount(t, d, "public.notes", 2)
	requireAnalyzeCount(t, d, "public.orders", 2)
}

// waitModified waits (up to 30 s) until table's rows modified since its
// last ANALYZE reach want.
func waitModified(t *testing.T, d liveDB, table string, want int64) {
	t.Helper()
	waitMods(t, d, table, want, func(n int64) bool { return n >= want })
}

// waitModifiedAtMost waits until the count is at most want: before
// PostgreSQL 15 the statistics collector reports an ANALYZE's reset late.
func waitModifiedAtMost(t *testing.T, d liveDB, table string, want int64) {
	t.Helper()
	waitMods(t, d, table, want, func(n int64) bool { return n <= want })
}

// waitMods waits until done holds for table's rows modified since its
// last ANALYZE, once the pool's sessions reported their counts
// (testdb.FlushIdleSessions): PostgreSQL 14 sends a session's counts only
// as a statement ends 500 ms or more after its last report, never while
// it idles in the pool.
func waitMods(t *testing.T, d liveDB, table string, want int64, done func(int64) bool) {
	t.Helper()
	if err := testdb.FlushIdleSessions(d.ctx, d.pool); err != nil {
		t.Fatalf("report the fixture's statistics: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int64
		if err := d.pool.QueryRow(d.ctx, `SELECT n_mod_since_analyze FROM pg_stat_user_tables
			WHERE relid = to_regclass($1)`, table).Scan(&n); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if done(n) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s has %d rows modified, want %d", table, n, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (u *upgradeEngine) awaitReindex(t *testing.T, id, before int64) {
	t.Helper()
	for range 14 {
		p := u.plan(t, id)
		if len(p.Steps) != 3 || p.Status == changeplan.StatusHalted {
			t.Fatalf("unexpected plan during recovery: %s, %+v", p.Status, p.Steps)
		}
		r := p.Steps[2].Runtime
		rebuilt := filenode(t, u.d, "public.notes_a") != before
		if rebuilt && (p.Steps[0].Runtime.State != changeplan.StateKept ||
			p.Steps[1].Runtime.State != changeplan.StateKept) {
			t.Fatal("reindexed before all statistics were kept")
		}
		if rebuilt && r.State == changeplan.StateJudging {
			return
		}
		u.ticks(t, 1)
	}
	t.Fatalf("expected index rebuild and verification: %+v", u.plan(t, id).Steps)
}

func (u *upgradeEngine) assertStepTwoAfterStepOne(t *testing.T, id int64) {
	t.Helper()
	p := u.plan(t, id)
	seen := map[int64]bool{}
	for i, table := range []string{"public.notes", "public.orders"} {
		a, b := p.Steps[i].Runtime, p.Steps[i+1].Runtime
		if a.State != changeplan.StateKept || a.VerdictAt == nil || b.ExecutedAt == nil ||
			b.ExecutedAt.Before(*a.VerdictAt) || a.ActionLogID == nil || seen[*a.ActionLogID] {
			t.Fatalf("step %d: %+v, successor %+v: want distinct verified predecessor", i+1, a, b)
		}
		seen[*a.ActionLogID] = true
		o, err := verify.NewOutcomeStore(u.d.pool).Get(u.d.ctx, *a.ActionLogID)
		if err != nil || o.ActionLogID != *a.ActionLogID || o.Verdict == "" ||
			o.Verdict == verify.OutcomeUnverifiable || !analyzed(t, u.d, table) {
			t.Fatalf("missing per-table receipt for %s: %+v %v", table, o, err)
		}
	}
}

func requireAnalyzeCount(t *testing.T, d liveDB, table string, want int) {
	t.Helper()
	var n int
	err := d.pool.QueryRow(d.ctx, `SELECT analyze_count FROM pg_stat_user_tables
		WHERE relid=to_regclass($1)`, table).Scan(&n)
	if err != nil || n != want {
		t.Fatalf("manual ANALYZE count for %s = %d (%v), want %d", table, n, err, want)
	}
}
