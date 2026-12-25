package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/clone"
)

const (
	isolationRefusal = "clone isolation could not be verified. No experiment was run."
	cloneUnreachable = "clone endpoint unreachable. No experiment was run."
	limits           = `SET LOCAL search_path=pg_catalog,pg_temp;
  SET LOCAL statement_timeout='5s'; SET LOCAL lock_timeout='500ms';
  SET LOCAL idle_in_transaction_session_timeout='10s';
  SET LOCAL max_parallel_workers_per_gather=0;
  SET LOCAL work_mem='4MB'; SET LOCAL maintenance_work_mem='32MB'; SET LOCAL jit=off`
)

// GuardedConnect validates the provider endpoint. Verify the backend again
// in the exact transaction that holds the table lock and executes the probes.
func (r *Runner) rehearse(ctx context.Context, cl clone.Clone, out *Result) (why string) {
	pool, err := clone.GuardedConnect(ctx, cl, clone.PoolIdentity(r.Production))
	if err != nil {
		return connectRefusal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return cloneUnreachable
	}
	defer func() {
		if err := rollback(tx); err != nil {
			why = "clone transaction rollback unconfirmed"
		}
	}()
	if _, err := tx.Exec(ctx, limits); err != nil {
		return "could not enforce clone resource limits"
	}
	if !r.isolated(ctx, tx) {
		return isolationRefusal
	}
	q := out.Request
	if _, err := tx.Exec(ctx, "LOCK TABLE ONLY "+q.relation()+
		" IN SHARE ROW EXCLUSIVE MODE NOWAIT"); err != nil {
		return "clone relation unavailable or busy"
	}
	s, err := readState(ctx, tx, q)
	if err != nil {
		return "clone fidelity could not be established for the column"
	}
	out.Fidelity.Clone = s
	if reason := fidelityReason(out.Fidelity.Source, s); reason != "" {
		return reason
	}
	out.Fidelity.Matched = true
	return measure(ctx, tx, out)
}

// connectRefusal names why the clone could not be used: an identity that
// is production or could not be verified, or an endpoint that did not
// answer (a bad DSN, a refused connection or a failed ping).
func connectRefusal(err error) string {
	if errors.Is(err, clone.ErrTargetIsProduction) || errors.Is(err, clone.ErrTargetUnverified) {
		return isolationRefusal
	}
	return cloneUnreachable
}

func (r *Runner) isolated(ctx context.Context, tx pgx.Tx) bool {
	prod, err := clone.ProductionIdentity(ctx, clone.PoolIdentity(r.Production))
	if err != nil {
		return false
	}
	var id clone.ServerIdentity
	err = tx.QueryRow(ctx, `SELECT pg_postmaster_start_time(),coalesce(inet_server_port(),0)`).
		Scan(&id.StartedAt, &id.ServerPort)
	return err == nil && !id.StartedAt.IsZero() && clone.RefuseProduction(prod, id) == nil
}

func measure(ctx context.Context, tx pgx.Tx, out *Result) string {
	q := out.Request
	predicate := q.column() + " IS NOT NULL"
	if q.Probe == IntegerZero {
		predicate = q.column() + " = 0"
	}
	from := " FROM ONLY " + q.relation() + " WHERE " + predicate
	var count int64
	if err := tx.QueryRow(ctx, "SELECT count(*)"+from).Scan(&count); err != nil {
		return "clone aggregate could not be measured within the resource limits"
	}
	old := out.Fidelity.Clone.effective()
	probe := func(target int, refresh bool) (*Measurement, error) {
		return observe(ctx, tx, q, from, target, count, refresh)
	}
	var err error
	if out.Before, err = probe(old, false); err != nil {
		return "baseline estimate unavailable"
	}
	if out.Control, err = probe(old, true); err != nil {
		return "control refresh or estimate failed"
	}
	if _, err := tx.Exec(ctx, q.setting(q.Target)); err != nil {
		return "clone target change failed"
	}
	state, err := readState(ctx, tx, q)
	if err != nil || state.Target != q.Target ||
		state.RelationOID != out.Fidelity.Clone.RelationOID {
		return "clone target read-back failed"
	}
	if out.After, err = probe(q.Target, true); err != nil {
		return "new target refresh or estimate failed"
	}
	return ""
}

// EXPLAIN is plan-only. The separately bounded aggregate supplies actual
// rows. Its value and the estimated row count are the only query outputs
// retained. Neither a plan nor raw application values leave the adapter.
func observe(ctx context.Context, tx pgx.Tx, q Request, from string, target int,
	actual int64, refresh bool) (*Measurement, error) {
	m := Measurement{Target: target, Actual: actual}
	if refresh {
		start := time.Now()
		if _, err := tx.Exec(ctx, q.analyze()); err != nil {
			return nil, err
		}
		m.RefreshMS = time.Since(start).Milliseconds()
	}
	var raw []byte
	err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) SELECT 1"+from).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Plan struct {
			Rows int64 `json:"Plan Rows"`
		} `json:"Plan"`
	}
	if len(raw) > 65536 || json.Unmarshal(raw, &rows) != nil || len(rows) != 1 ||
		rows[0].Plan.Rows <= 0 {
		return nil, errors.New("no bounded plan estimate")
	}
	m.Estimate = rows[0].Plan.Rows
	m.ErrorRows = max(m.Estimate-actual, actual-m.Estimate)
	return &m, nil
}
