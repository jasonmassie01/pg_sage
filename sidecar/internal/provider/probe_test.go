package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/testdb"
)

type probeResult struct {
	value *string
	err   error
}

func (r probeResult) Scan(dst ...any) error {
	*dst[0].(**string) = r.value
	return r.err
}

type scriptedProbe struct {
	t     *testing.T
	calls int
	final probeResult
}

func (p *scriptedProbe) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	order := Probes()
	if p.calls >= len(order) || sql != order[p.calls].SQL || len(args) != 0 {
		p.t.Fatalf("unexpected discovery statement %d: %s", p.calls, sql)
	}
	p.calls++
	if ctx.Err() != nil {
		return probeResult{err: ctx.Err()}
	}
	if p.calls == 1 {
		return probeResult{err: &pgconn.PgError{Code: "42883"}}
	}
	if p.calls < len(order) {
		return probeResult{}
	}
	return p.final
}

func TestProbeFallbacksAndNegativeEvidence(t *testing.T) {
	t.Parallel()
	Probes()[4].Also[0] = "changed"
	for _, provider := range []string{"azure", "horizondb", "lakebase", "neon", "supabase", "alloydb",
		"cloud-sql", "rds", "self-managed"} {
		q := &scriptedProbe{t: t}
		if provider != "self-managed" {
			q.final.value = &provider
		}
		got, err := ProbeOnce(t.Context(), q, ProbeTimeout)
		if got != provider || err != nil || q.calls != 5 {
			t.Errorf("%s: got %q after %d, %v", provider, got, q.calls, err)
		}
	}
}

func TestInconclusiveProbeDoesNotAssumeSelfManaged(t *testing.T) {
	t.Parallel()
	denied := &pgconn.PgError{Code: "42501"}
	q := &scriptedProbe{t: t, final: probeResult{err: denied}}
	got, err := ProbeOnce(t.Context(), q, ProbeTimeout)
	if got != "unknown" || !errors.Is(err, denied) || !strings.Contains(err.Error(), "azure") {
		t.Fatalf("denied last check: %q, %v", got, err)
	}
	q.calls = 0
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = ProbeOnce(ctx, q, time.Second)
	if got != "unknown" || !errors.Is(err, context.Canceled) || q.calls != 0 {
		t.Fatalf("canceled before detection: %q, %v, calls=%d", got, err, q.calls)
	}
	got, err = ProbeOnce(t.Context(), q, 0)
	if got != "unknown" || !errors.Is(err, context.DeadlineExceeded) || q.calls != 1 {
		t.Fatalf("expired first check: %q, %v, calls=%d", got, err, q.calls)
	}
}

// Per-session settings must not make an Azure endpoint look like HorizonDB.
func TestProbeAzureOnPostgres(t *testing.T) {
	ctx := t.Context()
	c, err := pgx.Connect(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	const settings = `SELECT set_config('azure.extensions','',false),
 set_config('horizondb_wait_stats.enabled','true',false)`
	if _, err = c.Exec(ctx, settings); err != nil {
		t.Fatal(err)
	}
	got, err := ProbeOnce(ctx, c, ProbeTimeout)
	if got != "azure" || err != nil {
		t.Fatalf("user setting: got %q, %v", got, err)
	}
}
