package forecaster

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// settleTime is how long after midnight a snapshot of the day before can
// still arrive.
const settleTime = 15 * time.Minute

// systemHistory remembers the daily system totals. The rules read finished
// days only, and those do not change until the next day begins.
type systemHistory struct {
	mu       sync.Mutex
	today    time.Time
	lookback int
	aggs     []DaySystemAgg
}

// days returns the totals of the lookback days before today, read once for
// each day after settleTime. The caller owns the result.
func (h *systemHistory) days(ctx context.Context, pool *pgxpool.Pool, lookback int,
	today, now time.Time) ([]DaySystemAgg, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.today.Equal(today) && !today.IsZero() && h.lookback == lookback {
		return slices.Clone(h.aggs), nil
	}
	aggs, err := QueryDailySystemAggs(ctx, pool, lookback)
	if err != nil {
		return nil, err
	}
	if now.Sub(today) >= settleTime {
		h.today, h.lookback, h.aggs = today, lookback, aggs
	}
	return slices.Clone(aggs), nil
}
