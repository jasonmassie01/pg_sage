package analyzer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// Each cycle starts with committed counters. A failed insert, an interrupted
// cycle and a restart therefore all retry against the same predecessor.
// Only the cycle goroutine owns these changes. No connection spans a cycle.
type subscriptionChanges struct {
	changed   map[string]subscriptionObservation
	retired   []uint32
	loadErr   error
	remaining time.Duration
	rejected  map[string]error
}

type subscriptionObservation struct {
	OID             uint32     `json:"oid"`
	Apply           int64      `json:"apply"`
	Tables          int64      `json:"tables"`
	Sequence        int64      `json:"sequences"`
	Reset           *time.Time `json:"reset_at"`
	At              time.Time  `json:"observed_at"`
	requiresFinding bool
}

func (a *Analyzer) prepareSubscriptions(ctx context.Context, cur *collector.Snapshot) {
	if a.pool == nil || !hasSubscriptions(cur, nil) {
		return
	}
	e := a.cyclePack()
	if e.disabled["subscription_errors"] || e.disabledRules["subscription_errors"] {
		return
	}
	prior, err := a.subscriptionObservations(ctx)
	if err != nil {
		e.subscriptions = &subscriptionChanges{loadErr: err}
	} else {
		e.subscriptions = a.extras.compareSubscriptions(cur, prior)
	}
	if e.subscriptions.loadErr != nil {
		e.missing("subscription history unavailable", "subscription_errors")
		return
	}
	e.subscriptions.remaining = a.catalog().Timeouts.Statement
	if e.subscriptions.remaining <= 0 {
		e.subscriptions.remaining = config.DefaultQueryTimeoutMs * time.Millisecond
	}
}

func (a *Analyzer) subscriptionObservations(ctx context.Context) (
	map[uint32]subscriptionObservation, error) {
	rows, err := a.catalog().Query(ctx, `/* pg_sage analyzer */
	    SELECT subscription_oid, apply_count, table_count, sequence_count, stats_reset, observed_at
	    FROM sage.subscription_observation`)
	if err != nil {
		return nil, fmt.Errorf("read subscription history: %w", err)
	}
	defer rows.Close()
	prior := map[uint32]subscriptionObservation{}
	for rows.Next() {
		var r subscriptionObservation
		err := rows.Scan(&r.OID, &r.Apply, &r.Tables, &r.Sequence, &r.Reset, &r.At)
		if err != nil {
			return nil, fmt.Errorf("scan subscription history: %w", err)
		}
		prior[r.OID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("finish reading subscription history: %w", err)
	}
	return prior, nil
}

func (r subscriptionObservation) counts() subscriptionCounts {
	c := subscriptionCounts{apply: r.Apply, table: r.Tables, sequence: r.Sequence}
	if r.Reset != nil {
		c.reset = *r.Reset
	}
	return c
}

// A missing counter keeps its predecessor. A missing identity in a complete
// catalog retires it. Name-only snapshots cannot inherit an OID's counters.
func (e *RuleExtras) compareSubscriptions(cur *collector.Snapshot,
	prior map[uint32]subscriptionObservation) *subscriptionChanges {
	p := &subscriptionChanges{changed: map[string]subscriptionObservation{}}
	seen := make(map[string]subscriptionCounts, len(cur.Subscriptions))
	for _, s := range cur.Subscriptions {
		key := subscriptionKey(s)
		if s.OID == 0 {
			if last, ok := e.subErrorsSeen[key]; ok {
				seen[key] = last
			}
			continue
		}
		last, known := prior[s.OID]
		delete(prior, s.OID)
		if known {
			seen[key] = last.counts()
		}
		c, valid := readSubscriptionCounts(s)
		if !valid {
			continue
		}
		at := cur.CollectedAt
		if s.ReadAt != nil {
			at = *s.ReadAt
		}
		if known && !at.Truncate(time.Microsecond).After(last.At) {
			p.loadErr = fmt.Errorf("stale subscription reading for %s", key)
			return p
		}
		delta, reset := c.since(seen[key])
		if !known || reset || delta.total() > 0 {
			p.changed[key] = subscriptionObservation{OID: s.OID, Apply: c.apply,
				Tables: c.table, Sequence: c.sequence, Reset: s.StatsReset, At: at,
				requiresFinding: c.alert(s.Enabled, known, delta)}
		}
	}
	e.subErrorsSeen = seen
	for oid := range prior {
		p.retired = append(p.retired, oid)
	}
	return p
}

// A changed counter that generated a finding is acknowledged inside that
// finding's transaction. The batch must never acknowledge it again, even
// when the write fails. Suppression decisions use that same transaction.
func (p *subscriptionChanges) upsert(ctx context.Context, pool *pgxpool.Pool,
	f Finding, ev Evidence) (upsertOutcome, error) {
	if p == nil || f.Category != "subscription_errors" {
		return upsertOne(ctx, pool, f, ev)
	}
	r, changed := p.changed[f.ObjectIdentifier]
	if !changed {
		return upsertOne(ctx, pool, f, ev)
	}
	delete(p.changed, f.ObjectIdentifier)
	if err := p.rejected[f.ObjectIdentifier]; err != nil {
		return outcomeSkipped, err
	}
	var outcome upsertOutcome
	err := p.boundedWrite(ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			err := acknowledgeSubscriptions(ctx, tx, []subscriptionObservation{r})
			if err != nil {
				return err
			}
			outcome, err = upsertOne(ctx, tx, f, ev)
			return err
		})
	})
	return outcome, err
}

// New quiet baselines and reset-to-zero readings need one write in total.
// The number of statements stays constant for a healthy subscription fleet.
func (p *subscriptionChanges) finish(ctx context.Context, pool *pgxpool.Pool) error {
	if p == nil {
		return nil
	}
	if p.loadErr != nil {
		return p.loadErr
	}
	if len(p.retired) == 0 && len(p.changed) == 0 {
		return nil
	}
	return p.boundedWrite(ctx, func(ctx context.Context) error {
		return p.saveQuiet(ctx, pool)
	})
}

var errSubscriptionBudget = errors.New("subscription write budget exhausted")

// Charge only time spent on checkpoint writes. A blocked transaction
// cannot spend the budget again for each subscription, or cancel the
// caller's context for unrelated findings and suppression checks.
func (p *subscriptionChanges) boundedWrite(ctx context.Context,
	write func(context.Context) error) error {
	if p.remaining <= 0 {
		return errSubscriptionBudget
	}
	start := time.Now()
	attempt, cancel := context.WithTimeout(ctx, p.remaining)
	defer cancel()
	err := write(attempt)
	p.remaining -= time.Since(start)
	if err != nil && ctx.Err() == nil && errors.Is(attempt.Err(), context.DeadlineExceeded) {
		p.remaining = 0
		return fmt.Errorf("%w: %w", errSubscriptionBudget, err)
	}
	return err
}

func (p *subscriptionChanges) saveQuiet(ctx context.Context, pool *pgxpool.Pool) error {
	if len(p.retired) != 0 {
		_, err := pool.Exec(ctx, `/* pg_sage analyzer */
		    DELETE FROM sage.subscription_observation
		    WHERE subscription_oid = ANY($1::oid[])`, p.retired)
		if err != nil {
			return fmt.Errorf("retire subscription observations: %w", err)
		}
	}
	if len(p.changed) == 0 {
		return nil
	}
	batch := make([]subscriptionObservation, 0, len(p.changed))
	for _, r := range p.changed {
		if !r.requiresFinding {
			batch = append(batch, r)
		}
	}
	if len(batch) == 0 {
		return nil
	}
	return acknowledgeSubscriptions(ctx, pool, batch)
}

func acknowledgeSubscriptions(ctx context.Context, db findingDB,
	batch []subscriptionObservation) error {
	tag, err := db.Exec(ctx, `/* pg_sage analyzer */
	    INSERT INTO sage.subscription_observation AS prior
	        (subscription_oid, apply_count, table_count, sequence_count, stats_reset, observed_at)
	    SELECT oid, apply, tables, sequences, reset_at, observed_at
	    FROM jsonb_to_recordset($1::jsonb) AS r(oid oid, apply bigint, tables bigint,
	        sequences bigint, reset_at timestamptz, observed_at timestamptz)
	    ON CONFLICT (subscription_oid) DO UPDATE
	    SET apply_count=EXCLUDED.apply_count, table_count=EXCLUDED.table_count,
	        sequence_count=EXCLUDED.sequence_count, stats_reset=EXCLUDED.stats_reset,
	        observed_at=EXCLUDED.observed_at
	    WHERE prior.observed_at < EXCLUDED.observed_at`, batch)
	if err != nil {
		return fmt.Errorf("acknowledge subscription counters: %w", err)
	}
	if tag.RowsAffected() != int64(len(batch)) {
		return fmt.Errorf("subscription reading superseded by another analyzer")
	}
	return nil
}
