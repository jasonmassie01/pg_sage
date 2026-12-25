package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/verify"
)

// A command tag alone cannot establish that a table was analyzed. Capture
// the manual counter separately from the metric used to judge its benefit.
type analyzeSample struct {
	analyzeTarget
	Count      int64      `json:"analyze_count"`
	Auto       int64      `json:"autoanalyze_count"`
	Mods       int64      `json:"n_mod_since_analyze"`
	Last       *time.Time `json:"last_analyze,omitempty"`
	Reset      *time.Time `json:"stats_reset,omitempty"`
	Postmaster time.Time  `json:"postmaster_started"`
	At         time.Time  `json:"sampled_at"`
}

type analyzeExecution struct {
	Before   analyzeSample `json:"before"`
	Finished time.Time     `json:"finished"`
	After    analyzeSample `json:"after"`
	Verified bool          `json:"verified"`
	Reason   string        `json:"reason,omitempty"`
}

const analyzeSampleSQL = `/* pg_sage executor */
SELECT d.datid,c.oid,c.relfilenode,s.analyze_count,s.autoanalyze_count,
       s.n_mod_since_analyze,s.last_analyze,d.stats_reset,
       pg_catalog.pg_postmaster_start_time(),pg_catalog.clock_timestamp()
FROM pg_catalog.pg_stat_user_tables s
JOIN pg_catalog.pg_class c ON c.oid=s.relid
JOIN pg_catalog.pg_stat_database d ON d.datname=current_database()
WHERE s.relid=pg_catalog.to_regclass($1)`

func (s *analyzeSample) read(ctx context.Context, q rowQuerier, a analyzeAdmission) error {
	err := q.QueryRow(ctx, analyzeSampleSQL, a.Name).Scan(&s.Database, &s.Relation, &s.Node,
		&s.Count, &s.Auto, &s.Mods, &s.Last, &s.Reset, &s.Postmaster, &s.At)
	if err != nil {
		return fmt.Errorf("read ANALYZE completion counters: %w", err)
	}
	if s.analyzeTarget != a.analyzeTarget {
		return errTargetChanged
	}
	return nil
}

// Both checks run on the actual transaction, inside the lock and statement
// deadlines. The after check runs while ANALYZE still holds its relation
// lock. A changed table or lost permission aborts the attempt.
func (p *analyzeExecution) guard(a analyzeAdmission, limitMB int64) DDLOption {
	return func(o *ddlOpts) {
		o.before = func(ctx context.Context, tx pgx.Tx) error {
			if err := a.recheck(ctx, tx, limitMB); err != nil {
				return err
			}
			return p.Before.read(ctx, tx, a)
		}
		o.after = func(ctx context.Context, tx pgx.Tx) error {
			if err := a.recheck(ctx, tx, limitMB); err != nil {
				return err
			}
			var held bool
			err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT pg_catalog.clock_timestamp(),
				EXISTS(SELECT FROM pg_catalog.pg_locks WHERE pid=pg_catalog.pg_backend_pid()
				 AND relation=$1 AND database=$2 AND locktype='relation'
				 AND mode='ShareUpdateExclusiveLock' AND granted)`, a.Relation, a.Database).
				Scan(&p.Finished, &held)
			if err != nil {
				return fmt.Errorf("check the ANALYZE relation lock: %w", err)
			}
			if !held {
				return errors.New("ANALYZE did not hold the approved table lock")
			}
			return nil
		}
	}
}

func (a analyzeAdmission) recheck(ctx context.Context, tx pgx.Tx, limitMB int64) error {
	now, err := readAnalyzeTable(ctx, tx, a.Name, limitMB)
	if err != nil {
		return err
	}
	if now.analyzeTarget != a.analyzeTarget {
		return errTargetChanged
	}
	return nil
}

// Use server times throughout. Reject a concurrent autoanalyze, reset, second
// manual run or a result from outside the transaction's measurement interval.
func (p analyzeExecution) consistent() bool {
	b, a := p.Before, p.After
	if (b.Reset == nil) != (a.Reset == nil) || (b.Reset != nil && !b.Reset.Equal(*a.Reset)) {
		return false
	}
	return b.Relation != 0 && b.Database != 0 && b.analyzeTarget == a.analyzeTarget &&
		!b.Postmaster.IsZero() && b.Postmaster.Equal(a.Postmaster) &&
		b.Count >= 0 && a.Count == b.Count+1 && a.Auto == b.Auto &&
		b.Mods >= 0 && a.Mods >= 0 && !b.At.IsZero() && a.Last != nil &&
		(b.Last == nil || a.Last.After(*b.Last)) && !a.Last.Before(b.At) &&
		!a.Last.After(p.Finished) && !a.At.Before(p.Finished)
}

// Never repeat the operation to manufacture a missing counter. PG14 can
// report late through its collector. An unreadable or stale observation
// remains unverifiable, with no cooldown or trust credit.
func (p *analyzeExecution) confirm(ctx context.Context, q rowQuerier, a analyzeAdmission) {
	wait, cancel := context.WithTimeout(ctx, statsSettle)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := p.After.read(wait, q, a); err != nil {
			p.Reason = "ANALYZE completion could not be read on the approved table"
			return
		}
		if p.consistent() {
			p.Verified = true
			return
		}
		if p.After.Count != p.Before.Count {
			p.Reason = "ANALYZE counters or timing do not isolate this action"
			return
		}
		select {
		case <-wait.Done():
			p.Reason = "ANALYZE manual counter did not advance in time"
			return
		case <-ticker.C:
		}
	}
}

// A retained or interrupted action without a completion receipt has no
// trustworthy execution proof. Its metric alone cannot earn a neutral.
func (p *analyzeExecution) judge(o *verify.Outcome) {
	if p == nil || !p.Verified || !p.consistent() {
		o.Verdict = verify.OutcomeUnverifiable
		o.Reason = "ANALYZE completion was not proved for this table"
		if p != nil && p.Reason != "" {
			o.Reason = p.Reason
		}
		return
	}
	before, after := float64(p.Before.Mods), float64(p.After.Mods)
	j := judgeMaintenance(verify.ClassAnalyze, before, after)
	o.Verdict, o.Reason = j.Verdict, j.Reason
	o.Observed = verify.Observed{Metric: j.Metric, Before: before, After: after,
		ChangePct: j.ObservedPct}
}
