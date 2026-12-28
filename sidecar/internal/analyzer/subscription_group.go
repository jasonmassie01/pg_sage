package analyzer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Share the commit cost of an alert burst without holding an unbounded
// number of locks. A failed group falls back to the independent path.
const subscriptionGroupSize = 16

var errUseIndividual = errors.New("fewer than two fresh subscription findings")

type subscriptionGroup struct {
	alerts   []Finding
	readings []subscriptionObservation
	outcomes []upsertOutcome
	rejected string
}

func (p *subscriptionChanges) openingGroup(findings []Finding) *subscriptionGroup {
	if p == nil || p.rejected != nil || len(p.changed) < 2 || len(findings) < 2 ||
		findings[0].Category != "subscription_errors" {
		return nil
	}
	g := &subscriptionGroup{}
	for _, f := range findings[:min(len(findings), subscriptionGroupSize)] {
		r, ok := p.changed[f.ObjectIdentifier]
		if f.Category != "subscription_errors" || !ok || !r.requiresFinding ||
			excludedFromAdvice(f) {
			break
		}
		g.readings = append(g.readings, r)
	}
	if len(g.readings) < 2 {
		return nil
	}
	g.alerts = findings[:len(g.readings)]
	g.outcomes = make([]upsertOutcome, len(g.alerts))
	// Concurrent analyzers must lock the same OIDs in the same order.
	slices.SortFunc(g.readings, func(a, b subscriptionObservation) int {
		return cmp.Compare(a.OID, b.OID)
	})
	return g
}

// Return the number consumed. Never report openings before commit. A
// rejected row keeps its original failure, while its peers may retry
// separately within the remaining budget. No failed write is acknowledged.
func (p *subscriptionChanges) saveGroup(ctx context.Context, pool *pgxpool.Pool,
	findings []Finding, ev Evidence, res *UpsertResult) int {
	g := p.openingGroup(findings)
	if g == nil {
		return 0
	}
	err := p.boundedWrite(ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return g.write(ctx, tx, ev)
		})
	})
	if err != nil {
		p.rejected = map[string]error{}
		switch {
		case errors.Is(err, errUseIndividual):
			// Preserve individual transactions when there is no fresh group.
		case errors.Is(err, errUpsertRaced):
			// The normal upsert rechecks an intervening opening.
		case g.rejected != "":
			p.rejected[g.rejected] = err
		default:
			// Group-wide error or uncertain commit. Re-read the persisted
			// predecessor on the next complete sample before retrying.
			for _, f := range g.alerts {
				p.rejected[f.ObjectIdentifier] = err
			}
		}
		return 0
	}
	for i, f := range g.alerts {
		delete(p.changed, f.ObjectIdentifier)
		res.record(g.outcomes[i], f)
	}
	return len(g.alerts)
}

func (g *subscriptionGroup) write(ctx context.Context, tx pgx.Tx, ev Evidence) error {
	history, err := g.history(ctx, tx)
	if err != nil {
		return err
	}
	if len(g.alerts)-len(history) < 2 {
		return errUseIndividual
	}
	if err := acknowledgeSubscriptions(ctx, tx, g.readings); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	var fresh []int
	for i, f := range g.alerts {
		// Existing identities still use every suppression, reopen and
		// escalation check. Only new ones can skip those lookups.
		if history[f.ObjectIdentifier] {
			g.outcomes[i], err = upsertOne(ctx, tx, f, ev)
		} else {
			var detail []byte
			detail, err = findingDetailJSON(f)
			if err == nil {
				batch.Queue(insertFindingSQL, insertFindingArgs(f, detail)...)
				fresh = append(fresh, i)
			}
		}
		if err != nil {
			g.rejected = f.ObjectIdentifier
			return err
		}
	}
	return g.insert(ctx, tx, batch, fresh)
}

func (g *subscriptionGroup) history(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	ids := make([]string, len(g.alerts))
	for i, f := range g.alerts {
		ids[i] = f.ObjectIdentifier
	}
	rows, err := tx.Query(ctx, `/* pg_sage analyzer */
	    SELECT DISTINCT object_identifier FROM sage.findings
	    WHERE category='subscription_errors' AND object_identifier=ANY($1::text[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read subscription finding history: %w", err)
	}
	defer rows.Close()
	history := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		history[key] = true
	}
	return history, rows.Err()
}

func (g *subscriptionGroup) insert(ctx context.Context, tx pgx.Tx,
	batch *pgx.Batch, fresh []int) (err error) {
	results := tx.SendBatch(ctx, batch)
	defer func() {
		if closeErr := results.Close(); err == nil {
			err = closeErr
		}
	}()
	for _, i := range fresh {
		tag, err := results.Exec()
		if err != nil {
			g.rejected = g.alerts[i].ObjectIdentifier
			return fmt.Errorf("insert: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return errUpsertRaced
		}
		g.outcomes[i] = outcomeOpened
	}
	return nil
}
