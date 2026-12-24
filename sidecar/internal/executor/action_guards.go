package executor

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// defaultCascadeCooldown applies when the cycles or interval are unset.
const defaultCascadeCooldown = 5 * time.Minute

// cascadeCooldown returns the cooldown duration for the cascade
// guard, computed from the live policy snapshot.
func (e *Executor) cascadeCooldown() time.Duration {
	cfg, _, _ := e.policySnapshot()
	if cfg == nil {
		return defaultCascadeCooldown
	}
	cycles := cfg.Trust.CascadeCooldownCycles
	interval := cfg.Collector.IntervalSeconds
	d := time.Duration(cycles) *
		time.Duration(interval) * time.Second
	if d == 0 {
		d = defaultCascadeCooldown
	}
	return d
}

// lookupFindingID retrieves the database ID for an open finding.
func (e *Executor) lookupFindingID(
	ctx context.Context, f analyzer.Finding,
) int64 {
	var id int64
	err := e.pool.QueryRow(ctx,
		`/* pg_sage executor */ SELECT id FROM sage.findings
		 WHERE category = $1
		   AND object_identifier = $2
		   AND status = 'open'
		   AND acted_on_at IS NULL
		 LIMIT 1`,
		f.Category, f.ObjectIdentifier,
	).Scan(&id)
	if err != nil {
		return 0
	}
	return id
}

// maxActionRetries controls the legacy exposure and non-SQL limits.
const maxActionRetries = 3

// oscillationLimit / oscillationWindowDays bound how many times pg_sage
// will repeat the SAME successful action on an object before backing off.
// An object that keeps reverting between cycles — e.g. an app re-creating
// an index pg_sage dropped as redundant — would otherwise churn forever
// (drop → recreate → drop → …). This is a persistent guard (reads the
// action log) so it survives restarts, unlike the in-memory cascade
// cooldown.
const (
	oscillationLimit      = 3
	oscillationWindowDays = 7
)

// A configured database may do upkeep again after one hour. Repeated
// structural churn backs off for a month after three repeats in a week.
// Neither is evidence the current issue has been resolved.
func (e *Executor) exceedsOscillationLimit(
	ctx context.Context, f analyzer.Finding, findingID int64,
) bool {
	if e.pool == nil || f.RecommendedSQL == "" {
		return false
	}
	limit, window := oscillationLimit, oscillationWindowDays*24*time.Hour
	pause := window
	if e.permissions != nil {
		pause = 30 * 24 * time.Hour
		switch ActionTypeForSQL(f.RecommendedSQL) {
		case "analyze_table", "vacuum_table":
			limit, window, pause = 1, time.Hour, time.Hour
		}
	}
	var held bool
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */
		WITH recent AS (
			SELECT executed_at FROM sage.action_log
			WHERE sql_executed=$1 AND executed_at > now()-make_interval(secs=>$2)
			AND outcome IN ('success','rolled_back','rollback_failed',
				'rollback_skipped','rollback_withheld')
		)
		SELECT EXISTS (SELECT 1 FROM recent r WHERE r.executed_at >
			now()-make_interval(secs=>$3) AND (SELECT count(*) FROM recent p
			WHERE p.executed_at BETWEEN r.executed_at-make_interval(secs=>$4)
			AND r.executed_at) >= $5)`,
		f.RecommendedSQL, (pause + window).Seconds(), pause.Seconds(),
		window.Seconds(), limit).Scan(&held)
	if err != nil {
		e.logFn("executor", "cannot check repeats for finding %d: %v", findingID, err)
		return true
	}
	if held && e.permissions == nil {
		e.retireLegacyFinding(ctx, findingID)
	}
	return held
}

// A success clears the failure history. A new recommendation on the same
// object is not an attempt to retry different SQL. Never count refusals.
func (e *Executor) exceedsMaxRetries(ctx context.Context, findingID int64) bool {
	if e.pool == nil {
		return false
	}
	var n int
	var age float64
	var legacy bool
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */
		WITH cur AS (
			SELECT category,object_identifier,NULLIF(recommended_sql,'') AS statement
			FROM sage.findings WHERE id=$1
		), recent AS (
			SELECT al.id,al.executed_at,al.outcome FROM sage.action_log al
			JOIN sage.findings prev ON prev.id=al.finding_id JOIN cur
			ON prev.category=cur.category AND prev.object_identifier=cur.object_identifier
			WHERE (cur.statement IS NULL OR al.sql_executed=cur.statement)
			AND al.executed_at > now()-interval '7 days'
			AND NOT EXISTS (SELECT FROM sage.verification v WHERE v.action_log_id=al.id
				AND v.reason LIKE 'not executed: %')
		)
		SELECT count(*),COALESCE(extract(epoch FROM now()-max(executed_at)),0)::float8,
			(SELECT statement IS NULL FROM cur)
		FROM recent a WHERE outcome='failed' AND (
			(SELECT statement IS NULL FROM cur) OR NOT EXISTS (
				SELECT FROM recent b WHERE b.outcome='success' AND
				(b.executed_at,b.id)>(a.executed_at,a.id)))`, findingID).Scan(&n, &age, &legacy)
	if err != nil {
		e.logFn("executor", "cannot check retries for finding %d: %v", findingID, err)
		return true
	}
	if legacy && e.permissions == nil {
		if n >= maxActionRetries {
			e.retireLegacyFinding(ctx, findingID)
			return true
		}
		return false
	}
	return n > 0 && age < retryDelay(n).Seconds()
}

// Old unbound embedders with opaque findings have no recommendation to
// re-open. The versioned runtime never uses this compatibility path.
func (e *Executor) retireLegacyFinding(ctx context.Context, id int64) {
	_, err := e.pool.Exec(ctx, `UPDATE sage.findings SET acted_on_at=now()
		WHERE id=$1 AND acted_on_at IS NULL AND NULLIF(recommended_sql,'') IS NULL`, id)
	if err != nil {
		e.logFn("executor", "retire legacy finding %d: %v", id, err)
	}
}

func retryDelay(failures int) time.Duration {
	switch failures {
	case 1:
		return 15 * time.Minute
	case 2:
		return time.Hour
	case 3:
		return 3 * time.Hour
	case 4:
		return 24 * time.Hour
	}
	if failures > 4 {
		return 7 * 24 * time.Hour
	}
	return 0
}

func (e *Executor) markFindingActioned(
	ctx context.Context,
	findingID int64,
	actionID int64,
) {
	tag, err := e.pool.Exec(ctx,
		`/* pg_sage executor */ UPDATE sage.findings
		 SET acted_on_at = now(),
		     action_log_id = $1,
		     status = 'resolved',
		     resolved_at = COALESCE(resolved_at, now())
		 WHERE id = $2`,
		actionID, findingID,
	)
	if err != nil {
		e.logFn("executor",
			"failed to mark finding %d resolved after action %d: %v",
			findingID, actionID, err)
		return
	}
	if tag.RowsAffected() == 0 {
		e.logFn("executor",
			"manual action %d did not resolve finding %d: finding missing or already changed",
			actionID, findingID)
	}
}
