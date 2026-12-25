//go:build integration

package srebench

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Each writer needs an independent logged heap. Sharing a sequence or an
// append page can make BufferContent the dominant wait after manifestation.
func TestWALStormFixture(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e := NewEnv(ctx, t, testdb.SkipUnlessLive(t))
	for _, noisy := range []bool{false, true} {
		p := commitStorm(24)
		if noisy {
			p = withNoise(p)
		}
		label := "clean"
		if noisy {
			label = "noise"
		}
		t.Run(label, func(t *testing.T) {
			defer func() {
				e.closeSessions()
				if err := p.Recover(ctx, e); err != nil {
					t.Errorf("recover storm: %v", err)
				}
				checkWALHeaps(t, ctx, e, 0)
			}()
			if err := p.Inject(ctx, e); err != nil {
				t.Fatal(err)
			}
			if err := p.Manifest(ctx, e); err != nil {
				t.Fatal(err)
			}
			checkWALHeaps(t, ctx, e, 24)
			if err := p.Valid(ctx, e); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkWALHeaps(t *testing.T, ctx context.Context, e *Env, want int) {
	t.Helper()
	var heaps, sequences int
	err := e.Pool.QueryRow(ctx, `SELECT
      count(*) FILTER (WHERE relkind='r' AND relpersistence='p'),
      count(*) FILTER (WHERE relkind='S')
      FROM pg_catalog.pg_class WHERE starts_with(relname,'bench_commits_')`).
		Scan(&heaps, &sequences)
	if err != nil || heaps != want || sequences != 0 {
		t.Fatalf("storm logged heaps=%d sequences=%d want %d and zero: %v", heaps, sequences, want, err)
	}
}
