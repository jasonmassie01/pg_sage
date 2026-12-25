package evidence

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Expose a review with no prior revision to external package tests.

func Build(ctx context.Context, tx pgx.Tx, database string, run, attempt int64, query string,
	calls int64, ratio float64, from, to time.Time) (Pilot, error) {
	return Recheck(ctx, tx, database, run, attempt, query, calls, ratio, from, to, "")
}
