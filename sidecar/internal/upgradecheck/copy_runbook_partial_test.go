package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Use a real read-only transaction. Project a stable PG18 database so the
// timing of the fault is independent of the runner version and installed locales.
type stopTextRead struct {
	pgx.Tx
	cancel context.CancelFunc
	server bool
	calls  *int
}

func (q stopTextRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch sql {
	case sourceSQL:
		return q.Tx.QueryRow(ctx, Tag+"SELECT 180007::int, 'orders'::text")
	case locProviderSQL:
		return q.Tx.QueryRow(ctx, Tag+"SELECT 'i'::text")
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

func (q stopTextRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch sql {
	case dbCollationSQL:
		return q.Tx.Query(ctx, Tag+"SELECT 'a'::text, 'b'::text, 'c'::text, 0::bigint WHERE false")
	case icuCollationSQL:
		*q.calls = 1
		return q.Tx.Query(ctx, Tag+"SELECT 'terms'::text, 'old'::text, 'new'::text, "+
			"'app.terms'::text, 1::bigint")
	}
	return q.Tx.Query(ctx, sql, args...)
}

func (q stopTextRead) Begin(ctx context.Context) (pgx.Tx, error) {
	if *q.calls > 0 {
		*q.calls++
		if q.server {
			return nil, &pgconn.PgError{Code: "57014", Message: "omitted internal detail"}
		}
		q.cancel()
		return nil, ctx.Err()
	}
	tx, err := q.Tx.Begin(ctx)
	q.Tx = tx
	return q, err
}

func (q stopTextRead) Commit(ctx context.Context) error {
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), q.Tx.Rollback(context.Background()))
	}
	return q.Tx.Commit(ctx)
}

func TestRehearsalTextCancellation(t *testing.T) {
	for _, server := range []bool{false, true} {
		t.Run(fmt.Sprint("server=", server), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			q := stopTextRead{Tx: lockSnapshot(t), cancel: cancel, server: server, calls: new(int)}
			c, err := readCopyText(ctx, q, copyDB{Name: "orders"}, copyServer{Version: 180007})
			if server && (sqlState(err) != "57014" || c.SQLState != "57014") ||
				!server && !errors.Is(err, context.Canceled) || *q.calls != 2 {
				t.Errorf("stop not honored on first interruption: %v, %d calls", err, *q.calls)
			}
			if c.ID != "U5" || c.Title == "" || !c.Incomplete || c.Status != Warn ||
				c.Total != 1 || len(c.Rows) != 1 || c.Rows[0]["qualified"] != "app.terms" ||
				c.Rows[0]["recorded"] != "old" || c.Rows[0]["actual"] != "new" ||
				!strings.Contains(c.Reason, "Rebuild") ||
				strings.Contains(fmt.Sprint(c, err), "omitted internal detail") {
				t.Fatalf("lost or misleading partial evidence: %+v, %v", c, err)
			}
		})
	}
}

func TestRehearsalSample(t *testing.T) {
	for _, total := range []int{MaxRows, MaxRows + 1} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				if n == 3 {
					c := Check{ID: "routine_settings", Title: "Routine settings", Status: Block,
						Total: total, Rows: make([]Row, MaxRows)}
					for i := range c.Rows {
						c.Rows[i] = Row{"object": fmt.Sprintf("app.fn%d()", i), "name": stringMode}
					}
					s.Checks[1] = c
				}
				return nil
			})
			if r.Status != Block || !r.Local.Complete || r.Local.Blockers != total ||
				r.Complete != (total == MaxRows) ||
				strings.Contains(r.Summary, "incomplete") != (total > MaxRows) {
				t.Fatalf("sample of %d: local %t, blockers %d, plan %t %s: %s", total,
					r.Local.Complete, r.Local.Blockers, r.Complete, r.Status, r.Summary)
			}
		})
	}
}

func TestRehearsalScope(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	for _, term := range []string{"role defaults", "indirect", "application-maintained"} {
		if !strings.Contains(r.Scope, term) {
			t.Errorf("clean scan should explain %q separately: %s", term, r.Scope)
		}
	}
}

func TestRehearsalVersionGap(t *testing.T) {
	// SQL NULL is collected as an empty version. Project it only at the
	// verdict boundary, where neither an error nor a mismatch has been proved.
	for _, kind := range []string{"collation", "database"} {
		for _, absent := range []string{"recorded", "actual", ""} {
			t.Run(kind+"/"+absent, func(t *testing.T) {
				t.Parallel()
				row := Row{"kind": kind, "name": "test", "recorded": "1", "actual": "2"}
				if absent != "" {
					row[absent] = ""
				}
				c := textVerdict(Check{Status: Pass, Total: 1, Rows: []Row{row},
					Totals: map[string]int{kind: 1}}, input{})
				c.ID = "U5"
				r := planSample(t, func(n int, s *copySnapshot) error {
					if n == 3 {
						s.Text = &c
					}
					return nil
				})
				missing := absent != ""
				if c.Status != Warn || c.Incomplete != missing || c.inventoryGap != missing ||
					r.Complete == missing || r.Text[1].Check.Total != 1 ||
					strings.Contains(c.Reason, "unavailable") != missing {
					t.Fatalf("missing %q: check %+v runbook complete %v", absent, c, r.Complete)
				}
				if missing && (r.Status != Unknown || strings.Contains(c.Reason, "versions differ")) {
					t.Errorf("incomplete evidence stated as fact: %s, %s", r.Status, c.Reason)
				}
			})
		}
	}
}

func TestRehearsalSharedStop(t *testing.T) {
	// A backend cancellation can arrive with the client context still open.
	// Preserve completed examples and leave every unvisited member unknown.
	for _, canceled := range []bool{true, false} {
		t.Run(fmt.Sprint(canceled), func(t *testing.T) {
			t.Parallel()
			calls := 0
			r := planSample(t, func(n int, s *copySnapshot) error {
				calls++
				if n == 1 {
					state := "42703"
					if canceled {
						state = "57014"
					}
					s.Shared[0] = Check{ID: "shared_objects", Status: Block, Total: 1,
						Incomplete: true, SQLState: state,
						Rows: []Row{{"kind": "encoding", "object": "7"}}}
				}
				return nil
			})
			if r.Status != Block || r.Complete || len(r.Shared[0].Rows) != 1 ||
				r.Shared[0].Rows[0]["object"] != "7" || len(r.Text) != 3 {
				t.Fatalf("partial findings lost: %+v", r)
			}
			if canceled && (calls != 1 || r.Local.Problem != copyInterrupted) ||
				!canceled && (calls != 5 || !r.Local.Complete) {
				t.Fatalf("unexpected snapshot count %d, local %+v", calls, r.Local)
			}
			for _, d := range r.Text {
				if (d.Check.Status == Pass) == canceled {
					t.Fatalf("wrong member evidence after %d calls: %+v", calls, d)
				}
			}
		})
	}
}

func TestRehearsalSharedLateStop(t *testing.T) {
	t.Parallel()
	calls := 0
	r := planSample(t, func(n int, s *copySnapshot) error {
		calls++
		if n == 1 {
			c := &s.Shared[1]
			c.gap("First read failed.", &pgconn.PgError{Code: "42703"})
			c.gap("Second read canceled.", &pgconn.PgError{Code: "57014"})
		}
		return nil
	})
	if calls != 1 || r.Complete || r.Status != Unknown || r.Local.Problem != copyInterrupted ||
		r.Shared[1].SQLState != "42703" || r.Text[0].Check.Status != Unknown {
		t.Fatalf("calls %d, first failure or stop missing: %+v", calls, r)
	}
}

func TestRehearsalSharedLoss(t *testing.T) {
	for _, code := range []string{"40001", "72000", "08006", "57P01"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			calls := 0
			r := planSample(t, func(n int, s *copySnapshot) error {
				calls++
				if n == 1 {
					s.Shared[1].gap("The snapshot was lost.", &pgconn.PgError{Code: code})
				}
				return nil
			})
			if calls != 1 || r.Complete || r.Status != Unknown || r.Local.Problem != copyInterrupted ||
				r.Shared[1].SQLState != code || r.Text[0].Check.Status != Unknown {
				t.Fatalf("calls %d after %s: %+v", calls, code, r)
			}
		})
	}
}
