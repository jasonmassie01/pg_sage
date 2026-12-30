package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Fail every read before any rows arrive. The companion integration tests
// exercise real savepoints, catalog results and simultaneous snapshots.
type copyFailedReads struct {
	pgx.Tx
	queries  []string
	args     [][]any
	cancelAt int
	cancel   context.CancelFunc
	timeout  int
}

func (r *copyFailedReads) Begin(context.Context) (pgx.Tx, error) { return r, nil }
func (r *copyFailedReads) Rollback(context.Context) error        { return nil }

func (r *copyFailedReads) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.queries = append(r.queries, sql)
	r.args = append(r.args, args)
	if len(r.queries) == r.cancelAt {
		r.cancel()
	}
	if len(r.queries) == r.timeout {
		return nil, &pgconn.PgError{Code: "57014", Message: "fixture_diagnostic"}
	}
	return nil, errors.New("fixture_diagnostic")
}

func TestReadCopyChecksInvalid(t *testing.T) {
	ctx := context.Background()
	tx := &copyFailedReads{}
	for _, bad := range []struct {
		ctx   context.Context
		tx    pgx.Tx
		major int
		word  string
	}{
		{nil, tx, 18, "context"},
		{ctx, nil, 14, "transaction"},
		{ctx, tx, -1, "14"},
		{ctx, tx, 0, "14"},
		{ctx, tx, 13, "14"},
		{ctx, tx, 19, "18"},
		{ctx, tx, 20, "18"},
	} {
		got, err := ReadCopyChecks(bad.ctx, bad.tx, bad.major)
		if len(got) != 0 || err == nil || !strings.Contains(err.Error(), bad.word) {
			t.Errorf("invalid input for PG%d returned %d checks and %v", bad.major, len(got), err)
		}
	}
	if len(tx.queries) != 0 {
		t.Fatalf("invalid inputs initiated %d reads", len(tx.queries))
	}
}

func TestReadCopyChecksCancellation(t *testing.T) {
	for _, stop := range []int{0, 1, 3, 4} {
		ctx, cancel := context.WithCancel(context.Background())
		tx := &copyFailedReads{cancelAt: stop, cancel: cancel}
		if stop == 0 {
			cancel()
		}
		got, err := ReadCopyChecks(ctx, tx, 18)
		cancel()
		// No positive observations precede cancellation in this fixture.
		if len(got) != 0 || !errors.Is(err, context.Canceled) || len(tx.queries) != stop {
			t.Errorf("cancel at %d returned %d reads, %d checks, %v",
				stop, len(tx.queries), len(got), err)
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	tx := &copyFailedReads{}
	got, err := ReadCopyChecks(ctx, tx, 14)
	if len(got) != 0 || len(tx.queries) != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expired deadline returned %d reads, %d checks, %v", len(tx.queries), len(got), err)
	}
}

func TestReadCopyChecksServerTimeout(t *testing.T) {
	for stop := 1; stop <= 4; stop++ {
		tx := &copyFailedReads{timeout: stop}
		got, err := ReadCopyChecks(context.Background(), tx, 15)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" ||
			strings.Contains(err.Error(), "fixture_diagnostic") || len(got) != stop ||
			len(tx.queries) != stop {
			t.Fatalf("timeout at %d: %d reads, %d checks and %v", stop, len(tx.queries), len(got), err)
		}
		last := got[stop-1]
		if last.Status != Unknown || !last.Incomplete || last.SQLState != "57014" ||
			last.Total != 0 || len(last.Rows) != 0 || strings.Contains(last.Reason, "fixture_diagnostic") {
			t.Fatalf("lost or unsafe timeout marker: %+v", last)
		}
	}
}

func TestReadCopyChecksBoundQueries(t *testing.T) {
	for major := 14; major <= 18; major++ {
		tx := &copyFailedReads{}
		got, err := ReadCopyChecks(context.Background(), tx, major)
		if err != nil || len(tx.queries) != 4 || len(got) != 4 {
			t.Fatalf("PG%d: %d reads, %d checks, %v", major, len(tx.queries), len(got), err)
		}
		for i, query := range tx.queries {
			c, args := got[i], tx.args[i]
			if !strings.HasPrefix(query, Tag) || len(args) == 0 || args[0] != 50 {
				t.Fatalf("PG%d %s: missing tag or bound row limit", major, c.ID)
			}
			if c.Status != Unknown || !c.Incomplete || c.SQLState != "" ||
				c.Total != 0 || c.Rows == nil || len(c.Rows) != 0 || c.Reason == "" {
				t.Errorf("PG%d: failed read counted as evidence: %+v", major, c)
			}
			if i < 2 {
				requireCopySettingsArgs(t, major, args)
			}
		}
		if !strings.Contains(tx.queries[0], "s.setrole = 0") ||
			strings.Contains(tx.queries[0], "pg_catalog.pg_roles") {
			t.Fatal("database-only read must exclude all role defaults")
		}
		encoded, err := json.Marshal(got)
		if err != nil || strings.Contains(string(encoded), "fixture_diagnostic") {
			t.Fatalf("unusable or unsanitized read failure, encoding error %v", err)
		}
	}
}

func requireCopySettingsArgs(t *testing.T, major int, args []any) {
	t.Helper()
	if len(args) != 2 {
		t.Fatalf("PG%d: wanted one limit and one list, got %d arguments", major, len(args))
	}
	names, ok := args[1].([]string)
	if !ok || !slices.Contains(names, stringMode) ||
		!slices.Contains(names, "escape_string_warning") ||
		slices.Contains(names, "stats_temp_directory") != (major == 14) ||
		slices.Contains(names, "force_parallel_mode") != (major < 16) ||
		slices.Contains(names, "old_snapshot_threshold") != (major < 17) ||
		slices.Contains(names, lockSetting) {
		t.Fatalf("PG%d received the wrong U6 setting names: %v", major, names)
	}
}
