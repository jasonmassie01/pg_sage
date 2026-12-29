package upgradecheck

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Supply synthetic source names in reverse order and include plpgsql.
// Only the input relation changes. PostgreSQL applies the production
// projection, exclusion, order and bound in a read-only transaction.
const limitInput = `WITH trial_extensions AS (
  SELECT ('trial_' || pg_catalog.lpad(i::text, 4, '0'))::name AS extname,
         '1.0'::text AS extversion
  FROM pg_catalog.generate_series($2::integer, 1, -1) AS g(i)
  UNION ALL SELECT 'plpgsql'::name, '1.0'::text
)
`

type limitSource struct {
	pgx.Tx
	n, reads int
	bound    any
}

func (s *limitSource) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	const source = "pg_catalog.pg_extension"
	s.reads++
	if sql != installedSQL || strings.Count(sql, source) != 1 || len(args) != 1 || s.reads != 1 {
		return nil, fmt.Errorf("expected one installed-extension query with one input and limit")
	}
	s.bound = args[0]
	query := strings.Replace(sql, source, "trial_extensions", 1)
	return s.Tx.Query(ctx, limitInput+query, args[0], s.n)
}

// Only this serial trial uses the disposable peer connection pool.
// The tracer observes arguments without changing the query or its result.
type limitPeer struct {
	requests [][]string
}

func (p *limitPeer) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if data.SQL == availableSQL {
		var names []string
		if len(data.Args) == 1 {
			names, _ = data.Args[0].([]string)
		}
		p.requests = append(p.requests, slices.Clone(names))
	}
	return ctx
}

func (*limitPeer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *limitPeer) check(t *testing.T, n int) {
	t.Helper()
	got := p.requests
	p.requests = nil
	if n == 0 {
		if len(got) != 0 {
			t.Error("empty inventory requested target versions")
		}
		return
	}
	if len(got) != 1 || len(got[0]) != min(n, 1000) {
		t.Errorf("source=%d, expected one request of %d names, got %d requests",
			n, min(n, 1000), len(got))
		return
	}
	for i, name := range got[0] {
		if name != fmt.Sprintf("trial_%04d", i+1) {
			t.Errorf("unexpected target name %q at position %d", name, i+1)
			return
		}
	}
}

func limitSQLCase(t *testing.T, ctx context.Context, tx pgx.Tx, in input, n int, shared bool) {
	t.Helper()
	src := &limitSource{Tx: tx, n: n}
	var f briefFacts
	if shared {
		f.installedErr = f.readExtensions(ctx, src, in)
		in.opts.brief = &f
	}
	c, err := checkExtensions(ctx, src, in)
	if err != nil {
		t.Fatalf("inventory size=%d shared=%t: %v", n, shared, err)
	}
	if src.reads != 1 || src.bound != 1001 {
		t.Errorf("n=%d shared=%t, source reads=%d bound=%v, want one read of at most 1,001",
			n, shared, src.reads, src.bound)
	}
	want := Block
	if n == 0 {
		want = Pass
	}
	if c.Status != want || c.Total != min(n, 1000) || len(c.Rows) != min(n, 50) ||
		c.Incomplete != (n > 1000) {
		t.Errorf("n=%d shared=%t U2=%s total=%d displayed=%d incomplete=%t",
			n, shared, c.Status, c.Total, len(c.Rows), c.Incomplete)
	}
	for i, r := range c.Rows {
		if r["extension"] != fmt.Sprintf("trial_%04d", i+1) || r["installed_version"] != "1.0" ||
			r["target"] != "not available" {
			t.Fatalf("n=%d shared=%t unexpected row %d: %v", n, shared, i+1, r)
		}
	}
	if n > 1000 {
		limitReason(t, "U2", c.Reason)
	}
	if shared {
		limitSQLBrief(t, in, c, f, n)
	}
}

func limitSQLBrief(t *testing.T, in input, c Check, f briefFacts, n int) {
	t.Helper()
	r := limitReport(c)
	r.Target, r.TargetDatabase = in.target, in.opts.TargetDatabase
	r.SourceMajor, r.SourceVersionNum = in.src.major, in.src.major*10000
	b := newBrief(r, f, BriefOptions{})
	if n > 1000 {
		limitGap(t, c, b, Block, 1000)
	} else if b.ExtensionPath.State != SectionKnown || len(b.ExtensionPath.Items) != n ||
		b.Blockers.State != SectionKnown || len(b.Blockers.Unknown) != 0 {
		t.Errorf("n=%d path=%s items=%d unresolved=%v", n, b.ExtensionPath.State,
			len(b.ExtensionPath.Items), b.Blockers.Unknown)
	}
	for i, item := range b.ExtensionPath.Items {
		if item.Extension != fmt.Sprintf("trial_%04d", i+1) || !item.Blocker ||
			item.InstalledVersion != "1.0" || len(item.TargetVersions) != 0 {
			t.Fatalf("n=%d incorrect unsupported path entry %d: %+v", n, i+1, item)
		}
	}
}

// SQL support only. Two disposable databases on one server test the U2
// reader directly. The existing paired tests exercise actual upgrade majors.
func TestPG19InventoryLimitSQL(t *testing.T) {
	src, dst := newDB(t, ""), newDB(t, "")
	trace := new(limitPeer)
	cfg := dst.cfg.Copy()
	cfg.ConnConfig.Tracer = trace
	peer, err := pgxpool.NewWithConfig(dst.ctx, cfg)
	if err != nil {
		t.Fatalf("create peer reader: %v", err)
	}
	t.Cleanup(peer.Close)
	in := input{src: source{major: src.major},
		target: Target{Major: dst.major, Method: PGUpgrade, Provider: "self-managed"},
		opts:   Options{TargetDB: peer, TargetDatabase: dst.name}}
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	err = pgx.BeginTxFunc(src.ctx, src.pool, options, func(tx pgx.Tx) error {
		for _, n := range []int{0, 1000, 1001, 2107, 1000} {
			for _, shared := range []bool{false, true} {
				limitSQLCase(t, src.ctx, tx, in, n, shared)
				trace.check(t, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("finish inventory read trial: %v", err)
	}
}
