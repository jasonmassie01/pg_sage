package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

func measuredEpisode(t *testing.T) *episode {
	t.Helper()
	c, id := fixture(t)
	ctx := context.Background()
	err := c.Pool.QueryRow(ctx, `UPDATE sage.review_run SET database_name=current_database()
  WHERE id=$1 RETURNING database_name`, id).Scan(&c.Database)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("pilot claim %v: %v", ep, err)
	}
	t.Cleanup(func() {
		if err := ep.finish(ctx, "concluded", "decision test complete"); err != nil {
			t.Error(err)
		}
	})
	end := time.Now().UTC().Truncate(time.Hour)
	start := end.Add(-2 * time.Hour)
	ep.Discovery = Discovery{QueryID: "-9223372036854775807", Calls: 10, Ratio: 2,
		From: &start, To: &end}
	return ep
}

func TestPilotRecommendationIsReadOnlyAndEvidenceBound(t *testing.T) {
	ctx := context.Background()
	e := measuredEpisode(t)
	first, err := e.pilot(ctx)
	if err != nil || first.Status != "observe" || first.Proposal != nil {
		t.Fatalf("%+v %v", first, err)
	}
	seed.Findings(t, e.Pool)
	p, err := e.pilot(ctx)
	if err != nil || p.Status != "proposed" || !p.AdvisoryOnly || len(p.Revision) != 64 ||
		p.Revision == first.Revision || p.QueryID != e.Discovery.QueryID || len(p.EvidenceIDs) < 3 ||
		len(p.Limitations) == 0 || len(p.Alternatives) == 0 ||
		p.Proposal == nil || p.Proposal.SQL != seed.DDL || p.Proposal.RollbackSQL != seed.DropDDL ||
		p.Proposal.Target != "public.pilot_ops" || p.Proposal.FindingID == "" {
		t.Fatalf("pilot %+v %v", p, err)
	}
	again, err := e.pilot(ctx)
	if err != nil || again.Revision != p.Revision {
		t.Fatalf("unstable revision %+v %v", again, err)
	}
	e.Discovery.Ratio = 2.2
	changed, err := e.pilot(ctx)
	if err != nil || changed.Revision == p.Revision {
		t.Fatalf("stale revision %+v %v", changed, err)
	}
	if err = e.stage(ctx, time.Now(), "decision", "done", "", p); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	var unchanged bool
	err = e.Pool.QueryRow(ctx, `SELECT output,to_regclass('public.pilot_ops_region') IS NULL
  AND NOT EXISTS(SELECT 1 FROM sage.action_queue WHERE proposed_sql=$2)
  FROM sage.review_stage_run WHERE run_id=$1 AND stage='decision'`, e.RunID, seed.DDL).
		Scan(&raw, &unchanged)
	var saved Pilot
	if err != nil || !unchanged || json.Unmarshal(raw, &saved) != nil ||
		saved.Revision != p.Revision || strings.Contains(string(raw), "private literal") {
		t.Fatalf("unexpected effects or receipt: %v, unchanged %v", err, unchanged)
	}
	checkPilotBindings(t, e, p)
	rejectMismatchedPilot(t, e)
}

func rejectMismatchedPilot(t *testing.T, e *episode) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`UPDATE sage.findings SET rollback_sql='DROP INDEX public.other'
   WHERE category='missing_index'`,
		`UPDATE sage.findings SET rollback_sql=detail->>'drop_ddl',
     recommended_sql=recommended_sql||'; SELECT 1' WHERE category='missing_index'`,
		`UPDATE sage.findings SET recommended_sql=detail->>'ddl',
    detail=jsonb_set(detail,'{queryids}','[-9223372036854775806]') WHERE category='missing_index'`,
		`UPDATE sage.findings SET detail=jsonb_set(detail,'{queryids}','[-9223372036854775807]')
   WHERE category='missing_index'; ALTER TABLE public.pilot_ops RENAME region TO old`,
		`ALTER TABLE public.pilot_ops RENAME old TO region;
   CREATE INDEX pilot_ops_region ON public.pilot_ops(region)`,
		`DROP INDEX public.pilot_ops_region;
   UPDATE sage.findings SET status='resolved' WHERE category='query_regression'`,
	} {
		if _, err := e.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
		got, err := e.pilot(ctx)
		if err != nil || got.Status != "observe" || got.Proposal != nil || got.Decision == "" {
			t.Fatalf("invalid recommendation accepted after %s: %+v %v", q, got, err)
		}
	}
}

// Concurrent ownership and cancellation are exercised by TestSingleOwnerAndFencing.
// The pilot itself is a read-only, single-owner stage.
func TestPilotRejectsMalformedAndUnbudgetedMeasurements(t *testing.T) {
	ctx := context.Background()
	e := measuredEpisode(t)
	e.Discovery.Ratio = 1.999
	remaining := e.Calls
	if p, err := e.pilot(ctx); err != nil || p.Proposal != nil || e.Calls != remaining {
		t.Fatalf("ordinary variation: %+v %v", p, err)
	}
	e.Discovery.Ratio = 2
	e.Discovery.QueryID = "1; SELECT 1"
	if p, err := e.pilot(ctx); err == nil || p.Proposal != nil || e.Calls != remaining {
		t.Fatalf("bad query id: %+v %v", p, err)
	}
	e.Discovery.QueryID = "101"
	e.Discovery.From = nil
	if p, err := e.pilot(ctx); err == nil || p.Proposal != nil || e.Calls != remaining {
		t.Fatalf("missing interval: %+v %v", p, err)
	}
	start := e.Discovery.To.Add(-2 * time.Hour)
	e.Discovery.From = &start
	e.Calls = 0
	if p, err := e.pilot(ctx); !errors.Is(err, ErrBudget) || p.Proposal != nil {
		t.Fatalf("spent unavailable budget: %+v %v", p, err)
	}
}

// A committed schema change must produce a different revision even when
// the visible table and column names and the recommendation are identical.
func checkPilotBindings(t *testing.T, e *episode, p Pilot) {
	t.Helper()
	ctx := context.Background()
	e.Discovery.Ratio = p.Ratio
	a := p.Proposal
	var oid uint32
	err := e.Pool.QueryRow(ctx, `SELECT 'public.pilot_ops'::regclass::oid`).Scan(&oid)
	if err != nil || oid == 0 || a.TableOID != oid || len(a.KeyAttributes) != 1 {
		t.Fatalf("catalog binding %+v expected oid %d: %v", a, oid, err)
	}
	k := a.KeyAttributes[0]
	if k.Name != "region" || k.Number != 1 || k.TypeOID != 25 || k.TypeMod != -1 ||
		k.NotNull || k.CollationOID == 0 {
		t.Fatalf("wrong attributes: %+v", k)
	}
	_, err = e.Pool.Exec(ctx, `ALTER TABLE public.pilot_ops ALTER region TYPE varchar(80)`)
	if err != nil {
		t.Fatal(err)
	}
	altered, err := e.pilot(ctx)
	if err != nil || altered.Revision == p.Revision || altered.Proposal == nil ||
		altered.Proposal.TableOID != oid || altered.Proposal.KeyAttributes[0].TypeOID == k.TypeOID ||
		altered.Proposal.KeyAttributes[0].TypeMod == k.TypeMod {
		t.Fatalf("stale type binding: %+v %v", altered, err)
	}
	if _, err = e.Pool.Exec(ctx, `DROP TABLE public.pilot_ops;
  CREATE TABLE public.pilot_ops(region text)`); err != nil {
		t.Fatal(err)
	}
	replaced, err := e.pilot(ctx)
	if err != nil || replaced.Revision == p.Revision || replaced.Proposal == nil ||
		replaced.Proposal.TableOID == oid || replaced.Proposal.KeyAttributes[0] != k {
		t.Fatalf("reused a dropped table: %+v %v", replaced, err)
	}
	checkUnrelatedLock(t, e, replaced)
}

// A conflicting lock on a different relation and a writer on the target
// should not be confused with a conflicting schema operation on the target.
func checkUnrelatedLock(t *testing.T, e *episode, p Pilot) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `LOCK TABLE sage.review_run IN ACCESS EXCLUSIVE MODE;
  LOCK TABLE public.pilot_ops IN ROW EXCLUSIVE MODE`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.pilot(ctx)
	if err != nil || r.Revision != p.Revision || r.Proposal == nil {
		t.Fatalf("unrelated or compatible lock blocked the proposal: %+v %v", r, err)
	}
}

// PilotDatabase exposes the evaluation database to the external acceptance
// test without an import cycle between coordinator and the approval helper.
var PilotDatabase = pilotDatabase

func pilotDatabase(t *testing.T) (*Coordinator, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "pilot_assembled"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err = schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	cfg.Trust.Level = "advisory"
	cfg.Safety.DDLTimeoutSeconds = 60
	cfg.Verify.WindowMinutes = 5
	c := &Coordinator{Pool: pool, Config: cfg, Owner: "leader",
		Platform: "postgres", Version: "17"}
	var id int64
	err = pool.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version,
  status,finished_at) VALUES(current_database(),'review','v1','done',now())
  RETURNING id,database_name`).Scan(&id, &c.Database)
	if err != nil {
		t.Fatal(err)
	}
	seed.Regression(t, pool)
	return c, id
}
