package srebench

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WALStorm gives each writer a different logged heap and no shared sequence.
// The common write path is PostgreSQL's WAL flush, not one hot heap page.
type WALStorm struct {
	heaps []string
}

// NewWALStorm creates every logged heap in a single transaction.
func NewWALStorm(ctx context.Context, pool *pgxpool.Pool, n int) (WALStorm, error) {
	if n < 1 {
		return WALStorm{}, fmt.Errorf("WAL storm needs at least one writer")
	}
	s := WALStorm{heaps: make([]string, n)}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i := range s.heaps {
			name := pgx.Identifier{uniqueName("bench_commits_")}.Sanitize()
			if _, err := tx.Exec(ctx, "CREATE TABLE "+name+" (v int)"); err != nil {
				return err
			}
			s.heaps[i] = name
		}
		return nil
	})
	if err != nil {
		return WALStorm{}, fmt.Errorf("create WAL storm heaps: %w", err)
	}
	return s, nil
}

// Worker returns a bounded one-row commit loop for one dedicated session.
// Keeping the loop on the server avoids inter-statement client idle time.
// On privileged test servers a short group-commit window makes the WAL
// lock visible even with very fast storage. No cluster settings are changed.
func (s WALStorm) Worker(i int) string {
	return fmt.Sprintf(`DO $$ DECLARE
        stop timestamptz := clock_timestamp() + interval '120 seconds';
    BEGIN
        PERFORM set_config('synchronous_commit', 'on', false);
        IF current_setting('is_superuser') = 'on' THEN
            PERFORM set_config('commit_siblings', '0', false);
            PERFORM set_config('commit_delay', '2000', false);
        END IF;
        WHILE clock_timestamp() < stop LOOP
            INSERT INTO %s (v) VALUES (1);
            COMMIT;
        END LOOP;
    END $$`, s.heaps[i])
}

// Drop removes this storm's tables after the dedicated sessions have ended.
func (s WALStorm) Drop(ctx context.Context, pool *pgxpool.Pool) error {
	if len(s.heaps) == 0 {
		return nil
	}
	_, err := pool.Exec(ctx, "DROP TABLE IF EXISTS "+strings.Join(s.heaps, ","))
	return err
}
