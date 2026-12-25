package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

type analyzeJob struct {
	pool     *pgxpool.Pool
	exec     *Executor
	id       int
	obj, sql string
}

func newAnalyzeJob(t *testing.T) analyzeJob {
	t.Helper()
	pool, name, id := manualFixture(t, `ANALYZE "public"."{table}";`)
	obj := "public." + name
	sql := "ANALYZE " + pgx.Identifier{"public", name}.Sanitize() + ";"
	job := analyzeJob{pool, withTestStandingGate(manualExecutor(pool)), id, obj, sql}
	job.exec.WithDatabaseName("shop")
	job.update(t, sql, `{}`)
	return job
}

func (j analyzeJob) update(t *testing.T, sql, detail string) {
	t.Helper()
	tag, err := j.pool.Exec(t.Context(), `UPDATE sage.findings SET object_type='table',
		category='stale_statistics',recommended_sql=$2,detail=$3::jsonb WHERE id=$1`,
		j.id, sql, detail)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update finding = %v %v", tag, err)
	}
}

func (j analyzeJob) load(t *testing.T, rows int) {
	t.Helper()
	ctx := t.Context()
	mustExec(t, j.pool, ctx, "ALTER TABLE "+j.obj+" SET (autovacuum_enabled=false)")
	conn, err := j.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "INSERT INTO "+j.obj+
		" SELECT x,x FROM generate_series(1,$1::int) x", rows); err != nil {
		t.Fatalf("load rows: %v", err)
	}
	err = testdb.ReportStats(ctx, conn.Conn(), `SELECT n_mod_since_analyze > 0
		FROM pg_stat_user_tables WHERE relid = to_regclass($1)`, "UPDATE "+j.obj+" SET a=a", j.obj)
	if err != nil {
		t.Fatalf("missing baseline for %s: %v", j.obj, err)
	}
}

func (j analyzeJob) manual(ctx context.Context) (int64, error) {
	return j.exec.ExecuteManual(ctx, j.id, j.sql, "", nil)
}

func (j analyzeJob) untouched(t *testing.T) {
	t.Helper()
	var count, actions int
	var open bool
	err := j.pool.QueryRow(t.Context(), `SELECT s.analyze_count,
		(SELECT count(*) FROM sage.action_log WHERE finding_id=f.id),
		f.status='open' AND f.acted_on_at IS NULL FROM pg_stat_user_tables s,sage.findings f
		WHERE s.relid=to_regclass($1) AND f.id=$2`, j.obj, j.id).Scan(&count, &actions, &open)
	if err != nil || count != 0 || actions != 0 || !open {
		t.Fatalf("expected open, untouched job, count=%d actions=%d open=%v err=%v",
			count, actions, open, err)
	}
}

func TestAnalyzeProofNoPrivilegeDespiteObserverOwnership(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	ctx := t.Context()
	acting, role := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("anread"))
	mustExec(t, j.pool, ctx, "GRANT pg_monitor TO "+pgx.Identifier{role}.Sanitize())
	notice, err := vpNotices(t, ctx, acting, j.sql)
	if err != nil || !strings.Contains(notice, "skipping") {
		t.Fatalf("expected warning-only PostgreSQL skip, got %q %v", notice, err)
	}
	j.exec.WithActionPool(acting)
	id, err := j.manual(ctx)
	if id != 0 || !errors.Is(err, ErrMaintenancePrivilegeMissing) ||
		!errors.Is(err, ErrActionWithheld) || ManualExecuteStatus(err) != 409 {
		t.Fatalf("missing maintenance privilege returned id=%d error=%v", id, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofExplicitMaintenancePermission(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	ctx := t.Context()
	acting, role := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("anowner"))
	r := pgx.Identifier{role}.Sanitize()
	if vpServerVersion(t, ctx, j.pool) >= maintainMinVersion {
		mustExec(t, j.pool, ctx, "GRANT MAINTAIN ON TABLE "+j.obj+" TO "+r)
	} else {
		mustExec(t, j.pool, ctx, "ALTER TABLE "+j.obj+" OWNER TO "+r)
	}
	j.exec.WithActionPool(acting)
	id, err := j.manual(ctx)
	if err != nil || id <= 0 {
		t.Fatalf("single authorized action returned %d %v", id, err)
	}
	requireAnalyzeProof(t, j.pool, id, j.obj)
}

func requireAnalyzeProof(t *testing.T, pool *pgxpool.Pool, id int64, obj string) {
	t.Helper()
	var ok bool
	err := pool.QueryRow(t.Context(), `SELECT s.analyze_count=1 AND s.last_analyze IS NOT NULL
		AND al.action_type='analyze' AND al.outcome='success'
		AND (al.before_state->'effect_target'->>'table_oid')::oid=s.relid
		AND COALESCE((al.before_state->'analyze_execution'->>'verified')::bool,false)
		FROM sage.action_log al,pg_stat_user_tables s
		WHERE al.id=$1 AND s.relid=to_regclass($2)`, id, obj).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("action %d lacks identity-bound completion, ok=%v err=%v", id, ok, err)
	}
	o := storedOutcome(t, pool, id)
	if o.Verdict != verify.OutcomeImproved || o.Observed.Before <= 0 ||
		o.Observed.After != 0 || o.Observed.Metric != verify.MetricModsSinceAnalyze {
		t.Fatalf("outcome should verify the reset, got %+v", o)
	}
}

func TestAnalyzeProofLiveSizeWinsOverFinding(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 70000)
	j.exec.cfg.Tuner.AnalyzeMaxTableMB = 1
	j.update(t, j.sql, `{"size_mb":0}`)
	var size int64
	err := j.pool.QueryRow(t.Context(), "SELECT pg_table_size(to_regclass($1))", j.obj).
		Scan(&size)
	if err != nil || size <= 1<<20 {
		t.Fatalf("fixture is not above 1 MiB cap, size=%d err=%v", size, err)
	}
	id, err := j.manual(t.Context())
	if id != 0 || !errors.Is(err, ErrActionWithheld) || !strings.Contains(err.Error(), "size") {
		t.Fatalf("oversized finding admitted, id=%d err=%v", id, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofReplacementWithSameName(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	tag, err := j.pool.Exec(ctx, `UPDATE sage.findings SET detail=
		jsonb_build_object('analyze_relid', to_regclass($1)::oid::bigint) WHERE id=$2`, j.obj, j.id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store snapshot OID: %v %v", tag, err)
	}
	mustExec(t, j.pool, ctx, "DROP TABLE "+j.obj+"; CREATE TABLE "+j.obj+" (a int,b int)")
	id, err := j.manual(ctx)
	if id != 0 || !errors.Is(err, errTargetChanged) {
		t.Fatalf("replacement accepted id=%d error=%v", id, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofRejectsMalformedIdentity(t *testing.T) {
	j := newAnalyzeJob(t)
	for _, raw := range []string{"0", "-1", "false", "null", "1.1", "4294967296", `"bad"`} {
		j.update(t, j.sql, `{"analyze_relid":`+raw+"}")
		id, err := j.manual(t.Context())
		if id != 0 || !errors.Is(err, ErrActionWithheld) {
			t.Fatalf("accepted malformed OID %s id=%d err=%v", raw, id, err)
		}
		j.untouched(t)
	}
}

func TestAnalyzeProofCycleChecksActionIdentity(t *testing.T) {
	j := newAnalyzeJob(t)
	acting, _ := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("ancycle"))
	e := ceilingExecutor(j.pool, 1000).WithActionPool(acting)
	f := analyzer.Finding{Category: "stale_statistics", ObjectIdentifier: j.obj,
		RecommendedSQL: j.sql, ActionRisk: "safe", Title: "pending statistics"}
	id, err := e.Apply(t.Context(), e.findingIntent(f, int64(j.id), false, nil))
	if id != 0 || !errors.Is(err, ErrMaintenancePrivilegeMissing) {
		t.Fatalf("unprivileged cycle executed id=%d err=%v", id, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofLegacyMetricAloneCannotEarnCredit(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	before := map[string]any{}
	j.exec.predictAction(t.Context(), j.sql, nil, before)
	data, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	id := insertVerifiedAction(t, j.pool, verifiedActionRow{
		sql: j.sql, before: string(data), executedAt: time.Now().UTC(),
	})
	j.exec.verifyImmediate(t.Context(), id)
	got := storedOutcome(t, j.pool, id)
	if got.Verdict != verify.OutcomeUnverifiable || !strings.Contains(got.Reason, "ANALYZE") {
		t.Fatalf("unproved, unchanged metric credited, got %+v", got)
	}
}
