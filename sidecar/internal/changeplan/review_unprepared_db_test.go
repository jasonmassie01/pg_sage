package changeplan

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
)

// Connection modes without server parameter descriptions (PgBouncer, Azure).
// pgx encodes every argument as text with no type there, so a Go struct or
// map bound to a jsonb parameter fails before reaching the server.
var unpreparedModes = []pgx.QueryExecMode{
	pgx.QueryExecModeCacheStatement, pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol,
}

func poolInMode(t *testing.T, base *pgxpool.Pool, mode pgx.QueryExecMode) *pgxpool.Pool {
	t.Helper()
	cfg := base.Config()
	cfg.ConnConfig.DefaultQueryExecMode = mode
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect in %s mode: %v", mode, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// The approval proof compares the stored prediction and measurement with
// the receipt. It must run, and match, on every connection mode.
func TestVerifyAttributionOnUnpreparedConnections(t *testing.T) {
	base := planPool(t, "unprepared_attribution")
	ctx := context.Background()
	p := mustCreate(t, NewStore(base), chain(1, 101))
	var run int64
	err := base.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version)
  VALUES ('orders','review','v1') RETURNING id`).Scan(&run)
	if err != nil {
		t.Fatal(err)
	}
	advice := &evidence.IndexAdvice{TableOID: 42, FindingID: "7", Target: "public.orders",
		SQL: p.Steps[0].ProposedSQL, RollbackSQL: p.Steps[0].RollbackSQL,
		KeyAttributes: []evidence.KeyAttribute{{Name: "c1", Number: 2, TypeOID: 25}}}
	r := &reviewReceipt{Run: run}
	r.Measurement.Pilot = &evidence.Pilot{Proposal: advice, EvidenceIDs: []string{"query/101"}}
	prediction, err := json.Marshal(advice)
	if err != nil {
		t.Fatal(err)
	}
	measurement, err := json.Marshal(p.Steps[0])
	if err != nil {
		t.Fatal(err)
	}
	_, err = base.Exec(ctx, `INSERT INTO sage.plan_step_origin(step_id,plan_id,run_id,origin,
  origin_ref,evidence_ids,prediction,measurement)
  VALUES ($1,$2,$3,'generator','sage-review/v1',$4,$5::jsonb,$6::jsonb)`,
		p.Steps[0].ID, p.ID, run, r.citations(p.Steps[0]), string(prediction),
		string(measurement))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range unpreparedModes {
		t.Run(mode.String(), func(t *testing.T) {
			tx, err := poolInMode(t, base, mode).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := r.verifyAttribution(ctx, tx, p, p.Steps[0]); err != nil {
				t.Fatalf("matching attribution refused: %v", err)
			}
			changed := p.Steps[0]
			changed.ProposedSQL += " WHERE false"
			err = r.verifyAttribution(ctx, tx, p, changed)
			const want = "the review evidence, prediction or measurement changed"
			if err == nil || err.Error() != want {
				t.Fatalf("changed measurement: %v", err)
			}
		})
	}
}

// An approved pack-backed step records its finding while it starts.
func TestPrepareFindingOnUnpreparedConnections(t *testing.T) {
	base := planPool(t, "unprepared_pack_finding")
	ctx := context.Background()
	p := createPackBridge(t, NewStore(base), "orders")
	for _, mode := range unpreparedModes {
		t.Run(mode.String(), func(t *testing.T) {
			pool := poolInMode(t, base, mode)
			e := &Engine{cfg: EngineConfig{Pool: pool, Database: "orders"}}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			id, err := e.prepareFinding(ctx, tx, p, p.Steps[0])
			if err != nil {
				t.Fatalf("record the pack finding: %v", err)
			}
			var hash, target string
			var step int64
			err = tx.QueryRow(ctx, `SELECT detail->>'pack_hash',detail->>'target',
  (detail->>'step_id')::bigint FROM sage.findings WHERE id=$1 AND category='plan_proposal'`,
				id).Scan(&hash, &target, &step)
			if err != nil || hash != p.PackHash || target != "public.orders" ||
				step != p.Steps[0].ID {
				t.Fatalf("finding %d detail: hash=%q target=%q step=%d err=%v",
					id, hash, target, step, err)
			}
		})
	}
}
