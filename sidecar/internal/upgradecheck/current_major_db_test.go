package upgradecheck

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/pgversion"
)

// A provider may offer no later version even on an older server. The same boundary
// applies to the community default on the newest known major.
func TestCurrentMajorBriefRefusesUnavailableUpgrade(t *testing.T) {
	d := newDB(t, "")
	newest := pgversion.NewestKnownMajor()
	opts := BriefOptions{NewestOfferedMajor: d.major}
	opts.inTx = func(context.Context, pgx.Tx) {
		t.Fatal("readiness checks ran for an invalid target")
	}
	for _, tc := range []struct {
		target Target
		why    string
	}{
		{Target{}, "must be above"},
		{Target{Major: d.major - 1, Method: Logical}, "must be above"},
		{Target{Major: newest + 1}, "newer than"},
		{Target{Major: newest, Method: "unknown"}, "method"},
	} {
		b, err := BuildBrief(d.ctx, d.pool, tc.target, opts)
		if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), tc.why) ||
			b.Database != "" || b.Hash != "" || !b.BuiltAt.IsZero() {
			t.Fatalf("target %+v on PG%d returned brief %q, error %v", tc.target, d.major, b.Hash, err)
		}
	}
	if d.major == newest {
		for _, offered := range []int{0, newest + 1} {
			opts.NewestOfferedMajor = offered
			b, err := BuildBrief(d.ctx, d.pool, Target{}, opts)
			if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), "must be above") ||
				b.Hash != "" {
				t.Fatalf("offer %d at ceiling returned %q, error %v", offered, b.Hash, err)
			}
		}
	}
}

func TestCurrentMajorMonitorRetriesCancelledReadThenEvaluatesDaily(t *testing.T) {
	d := newDB(t, "")
	now := at("2026-12-15")
	var due atomic.Int32
	opts := MonitorOptions{TargetMajor: d.major, Now: func() time.Time { return now },
		Due: func(major int, observed time.Time) bool {
			if major != d.major || !observed.Equal(now) {
				t.Errorf("due saw PG%d at %v, want PG%d at %v", major, observed, d.major, now)
			}
			due.Add(1)
			return true
		}, Provider: func() string {
			t.Error("a server at its target must not start a provider upgrade check")
			return ""
		}}
	if d.major == pgversion.NewestKnownMajor() {
		opts.TargetMajor = 0
	}
	m := NewMonitor(d.pool, opts)
	ctx, cancel := context.WithCancel(d.ctx)
	cancel()
	if f, err := m.Detect(ctx); !errors.Is(err, context.Canceled) || len(f) != 0 ||
		len(m.LastEvaluatedCategories()) != 0 || due.Load() != 0 {
		t.Fatalf("cancelled read: findings=%d evaluations=%d error=%v", len(f), due.Load(), err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f, err := m.Detect(d.ctx); err != nil || len(f) != 0 {
				t.Errorf("at target: findings=%d error=%v", len(f), err)
			}
		}()
	}
	wg.Wait()
	now = now.Add(24*time.Hour - time.Second)
	if n := len(detectIDs(t, d, m)); n != 0 || due.Load() != 1 ||
		len(m.LastEvaluatedCategories()) != 0 {
		t.Fatalf("before 24h: %d findings, %d evaluations", n, due.Load())
	}
	now = now.Add(time.Second)
	if n := len(detectIDs(t, d, m)); n != 0 || due.Load() != 2 ||
		!slices.Equal(m.LastEvaluatedCategories(), []string{Category}) {
		t.Fatalf("at 24h: %d findings, %d evaluations", n, due.Load())
	}
}

// These are standalone catalog probes. They do not assert that a same-major
// target is a valid upgrade. Run and BuildBrief have a separate validation gate.
func currentCatalog(t *testing.T, d liveDB) (pgx.Tx, input) {
	t.Helper()
	tx, err := catalogread.BeginSnapshot(d.ctx, d.pool, Tag, DefaultStatementTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(d.ctx); err != nil {
			t.Errorf("end catalog snapshot: %v", err)
		}
	})
	src, err := readSource(d.ctx, tx)
	if err != nil || src.major != d.major || src.database != d.name || src.locProvider == "" {
		t.Fatalf("wrong source: %+v, error %v", src, err)
	}
	return tx, input{src: src, target: Target{Major: d.major, Method: Logical}}
}

// An isolated savepoint failure must not erase or soften the next source finding.
func TestCurrentMajorFailedProbeDoesNotHideIdentityBlocker(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE TABLE public.messages (id int PRIMARY KEY)",
		"ALTER TABLE public.messages REPLICA IDENTITY NOTHING",
		"CREATE UNLOGGED TABLE public.scratch (id int)",
		"CREATE TABLE public.full_rows (id int)",
		"ALTER TABLE public.full_rows REPLICA IDENTITY FULL")
	tx, in := currentCatalog(t, d)
	write := check{id: "probe", title: "read-only probe", run: func(ctx context.Context, q pgx.Tx,
		_ input) (Check, error) {
		_, err := q.Exec(ctx, "INSERT INTO public.messages VALUES (1)")
		return Check{}, err
	}}
	if _, err := runOne(d.ctx, tx, write, in); err == nil {
		t.Fatal("snapshot accepted a write")
	} else if got := unknownFrom(write, err); got.SQLState != "25006" || got.Status != Unknown ||
		got.ID != write.id || len(got.Rows) != 0 {
		t.Fatalf("expected an unknown read-only violation, got %+v", got)
	}
	for method, want := range map[string]Status{Logical: Block, BlueGreen: Block, PGUpgrade: Warn} {
		in.target.Method = method
		got, err := runOne(d.ctx, tx, checks()[0], in)
		if err != nil || got.ID != "U1" || got.Status != want || got.Total != 1 || len(got.Rows) != 1 ||
			got.Rows[0]["table"] != "public.messages" || got.Rows[0]["replica_identity"] != "nothing" {
			t.Fatalf("%s identity check: %+v, error %v", method, got, err)
		}
	}
	if n := countRows(t, d, "SELECT count(*) FROM public.messages"); n != 0 {
		t.Fatalf("read-only probe left %d rows", n)
	}
	// U3 also checks publisher capacity for a new subscription. Do not
	// inherit a nondeterministic method from the U1 loop.
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		in.target.Method = method
		got, err := runOne(d.ctx, tx, checks()[2], in)
		if err != nil || got.ID != "U3" || got.Total != 0 || got.Rows == nil || len(got.Rows) != 0 {
			t.Fatalf("%s: expected no slots or subscriptions, got %+v, error %v", method, got, err)
		}
		if method == PGUpgrade {
			if got.Status != Pass || got.Incomplete {
				t.Fatalf("empty physical transfer: %+v", got)
			}
		} else if !got.Incomplete || got.Status == Pass ||
			!strings.Contains(got.Reason, "destination subscriber") {
			t.Fatalf("%s: missing destination capacity check: %+v", method, got)
		}
	}
}
