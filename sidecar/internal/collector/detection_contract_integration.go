//go:build integration

package collector

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
)

// ReadDetectorFixture runs the real acquisition cycle without starting the
// scheduler or persistence workers. Tests must not inject catalog facts.
func ReadDetectorFixture(ctx context.Context, db *pgxpool.Pool, cfg *config.Config) (*Snapshot, error) {
	var version int
	err := db.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)
	if err != nil {
		return nil, err
	}
	c := New(db, cfg, version, func(string, string, ...any) {})
	c.WithModelReadiness(func() bool { return false })
	return c.collect(ctx)
}
