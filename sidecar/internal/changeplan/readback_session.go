package changeplan

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/selfmonitor"
)

// readbackPool is where a readback step's setting is read. ALTER DATABASE
// SET reaches new sessions only, and a pooled session can predate the
// change, so that setting is read on a fresh physical session of the
// target database, as the executor's own readback does. The caller closes
// the returned pool through done.
func (d *DBVerdicts) readbackPool(ctx context.Context, s Step) (
	pool *pgxpool.Pool, done func(), err error) {
	a, ok := pgconf.ParseAlterDatabase(s.ProposedSQL)
	if s.ActionType != "alter_database_guc" || !ok {
		return d.pool, func() {}, nil
	}
	cfg := d.pool.Config()
	cfg.ConnConfig.Database = databaseIdent(a.Database)
	cfg.MinConns, cfg.MinIdleConns, cfg.MaxConns = 0, 0, 1
	selfmonitor.ConfigurePool(cfg)
	fresh, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("open a fresh session of database %s: %w",
			cfg.ConnConfig.Database, err)
	}
	return fresh, fresh.Close, nil
}

// databaseIdent is the database an ALTER DATABASE names: a quoted
// identifier verbatim, an unquoted one folded to lower case.
func databaseIdent(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return strings.ToLower(s)
}
