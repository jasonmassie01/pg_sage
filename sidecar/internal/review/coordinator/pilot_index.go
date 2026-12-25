package coordinator

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
)

func (e *episode) inspectPilot(ctx context.Context) (Pilot, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := e.Pool.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return Pilot{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const limits = `SET LOCAL statement_timeout='4s'; SET LOCAL lock_timeout='500ms'`
	if _, err = tx.Exec(ctx, limits); err != nil {
		return Pilot{}, err
	}
	d := e.Discovery
	p, estimate, err := evidence.Assess(ctx, tx, e.Database, e.RunID, e.Revision, d.QueryID,
		d.Calls, d.Ratio, *d.From, *d.To, "")
	if err != nil {
		return Pilot{}, fmt.Errorf("inspect regression findings and targets: %w", err)
	}
	e.Discovery.Planner = estimate
	return p, nil
}
