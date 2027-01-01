package upgradecheck

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// A check may combine several independent catalogs. Isolate each read so
// one missing permission cannot discard a confirmed risk from another.
func readPart(ctx context.Context, tx pgx.Tx, cols []string, query string,
	args ...any) ([]Row, int, error) {
	var rows []Row
	var total int
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		var err error
		rows, total, err = collect(ctx, sp, cols, query, args...)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	// Reject the whole observation before sampling or interpreting its fields.
	for _, row := range rows {
		for _, value := range row {
			if !catalogTextOK(tx, value) {
				return nil, 0, errCatalogEncoding
			}
		}
	}
	return rows, total, nil
}

// Preserve stronger outcomes. Do not expose raw server diagnostics to the
// report or erase a previous SQLSTATE if several sources are unavailable.
func (c *Check) gap(why string, err error) {
	c.Incomplete = true
	c.Status = worst(c.Status, Unknown)
	state := sqlState(err)
	c.interrupted = c.interrupted || copyInterruption(err) != nil
	if c.SQLState == "" {
		c.SQLState = state
	}
	if c.Reason != "" {
		c.Reason += " "
	}
	c.Reason += why
}

// Each catalog supplies at most MaxRows. Show evidence from each before
// using the rest of the budget on a long list from any one of them.
func sampleSources(groups ...[]Row) []Row {
	out := []Row{}
	for i := 0; i < MaxRows; i++ {
		before := len(out)
		for _, group := range groups {
			if i < len(group) {
				out = append(out, group[i])
			}
			if len(out) == MaxRows {
				return out
			}
		}
		if len(out) == before {
			break
		}
	}
	return out
}
