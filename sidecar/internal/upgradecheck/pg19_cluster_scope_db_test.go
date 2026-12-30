package upgradecheck

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The exclusive server serializes these tests with every other cluster-wide
// fixture. A package-local database alone cannot isolate shared defaults.
func clusterSources(t *testing.T) (liveDB, liveDB) {
	t.Helper()
	testdb.SkipUnlessLive(t)
	base := testdb.Exclusive(t, "isolate pg_upgrade sibling settings")
	return newDBOn(t, base, ""), newDBOn(t, base, "")
}

func clusterCurrent(t *testing.T, d liveDB) bool {
	t.Helper()
	if d.major < 19 {
		return false
	}
	target := Target{Major: 19}
	r, err := Run(d.ctx, d.pool, target, Options{})
	if !errors.Is(err, ErrInvalidTarget) || len(r.Checks) != 0 ||
		strings.Contains(string(clusterJSON(t, r)), clusterKey) {
		t.Fatalf("same-major check yielded a plan: %v", err)
	}
	return true
}

func runCluster(t *testing.T, d liveDB, want Status, rows ...clusterHit) clusterWire {
	t.Helper()
	rep, err := Run(d.ctx, d.pool, Target{Major: 19, Provider: "self-managed"}, Options{})
	if err != nil || len(rep.Checks) != 7 || rep.Database != d.name {
		t.Fatalf("lost local result: %d checks, error %v", len(rep.Checks), err)
	}
	if u := mustCheck(t, rep, "U6"); u.Status != Pass || u.Total != 0 {
		t.Fatalf("sibling data changed local U6: %+v", u)
	}
	total := 0
	for _, r := range rows {
		total += r.Count
	}
	c := readClusterWire(t, rep)
	if c.Status != want || !c.Incomplete || !c.Defaults || c.Checked != 1 ||
		c.Required == nil || *c.Required < 3 || c.Total != total || !slices.Equal(c.Rows, rows) ||
		!strings.Contains(strings.ToLower(c.Reason), "database") {
		t.Fatalf("expected %s, %d sibling settings, partial routine coverage: %+v", want, total, c)
	}
	return c
}

func TestPG19ClusterScopeSiblingDefaults(t *testing.T) {
	d, other := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	// Utility statements require a quoted identifier, never a value placeholder.
	db := pgx.Identifier{other.name}.Sanitize()
	other.exec(t, "ALTER DATABASE "+db+" SET standard_conforming_strings=off",
		"ALTER DATABASE "+db+" SET application_name='unrelated_cluster_marker'")
	c := runCluster(t, d, Block, clusterHit{stringMode, 1})
	b, err := BuildBrief(d.ctx, d.pool, Target{Provider: "self-managed"}, BriefOptions{})
	if err != nil || !reflect.DeepEqual(readClusterWire(t, b), c) ||
		!hasCheckBlocker(b, clusterKey) || hasCheckBlocker(b, "U6") ||
		!slices.Contains(b.Blockers.Unknown, clusterKey) || len(b.Checklist) != 7 ||
		!strings.Contains(b.Checklist[0].Detail, stringMode) {
		t.Fatalf("sibling default lost in brief: %+v err=%v", b.Blockers, err)
	}
	doc := string(clusterJSON(t, b))
	for _, hidden := range []string{other.name, "unrelated_cluster_marker", NoBlockersFound} {
		if strings.Contains(doc, hidden) {
			t.Errorf("unexpected sibling detail or clean summary %q", hidden)
		}
	}
	other.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on")
	runCluster(t, d, Block, clusterHit{"escape_string_warning", 1}, clusterHit{stringMode, 1})
	other.exec(t, "ALTER DATABASE "+db+" SET standard_conforming_strings=on",
		"ALTER DATABASE "+db+" SET escape_string_warning=off")
	runCluster(t, d, Block, clusterHit{"escape_string_warning", 1})
	other.exec(t, "ALTER DATABASE "+db+" RESET escape_string_warning")
	runCluster(t, d, Unknown)
	other.exec(t, "ALTER DATABASE "+db+" RESET ALL")
	runCluster(t, d, Unknown)
}

func TestPG19ClusterScopeRoutinesAndBoundaries(t *testing.T) {
	d, other := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	other.exec(t, `CREATE FUNCTION public.sibling_only(val int) RETURNS int LANGUAGE sql
		SET standard_conforming_strings=off AS 'SELECT val'`,
		`CREATE FUNCTION public.sibling_only(val text) RETURNS text LANGUAGE sql AS 'SELECT val'`)
	c := runCluster(t, d, Unknown)
	if !strings.Contains(strings.ToLower(c.Reason), "routine") {
		t.Fatal("a missing sibling routine scan needs an explicit next step")
	}
	rep, err := Run(other.ctx, other.pool, Target{Major: 19}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	u := mustCheck(t, rep, "U6")
	if u.Status != Block || u.Total != 1 || len(u.Rows) != 1 ||
		!strings.Contains(u.Rows[0]["object"], "sibling_only(val integer)") ||
		readClusterWire(t, rep).Total != 0 {
		t.Fatalf("the local routine must remain local and be counted once: %+v", u)
	}
	targets := []Target{{Major: 19, Method: Logical}, {Major: 19, Method: BlueGreen}}
	if d.major < 18 {
		targets = append(targets, Target{Major: 18})
	}
	for _, target := range targets {
		r, err := Run(d.ctx, d.pool, target, Options{})
		if err != nil || len(r.Checks) != 7 || strings.Contains(string(clusterJSON(t, r)), clusterKey) {
			t.Errorf("incorrect PG19 physical scope for %+v: %v", target, err)
		}
	}
}

func TestPG19ClusterScopeConcurrentSources(t *testing.T) {
	d, other := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	db := pgx.Identifier{other.name}.Sanitize()
	other.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on")
	type response struct {
		rep Report
		err error
	}
	results := make(chan response, 2)
	for _, src := range []liveDB{d, other} {
		go func() {
			r, err := Run(src.ctx, src.pool, Target{Major: 19}, Options{})
			results <- response{r, err}
		}()
	}
	seen := map[string]bool{}
	for range 2 {
		out := <-results
		if out.err != nil {
			t.Fatal(out.err)
		}
		seen[out.rep.Database] = true
		c := readClusterWire(t, out.rep)
		u := mustCheck(t, out.rep, "U6")
		if out.rep.Database == d.name && (c.Total != 1 || c.Status != Block || u.Total != 0) ||
			out.rep.Database == other.name && (c.Total != 0 || c.Status != Unknown || u.Total != 1) {
			t.Fatalf("crossed local and sibling outcomes: %+v %+v", c, u)
		}
	}
	if !seen[d.name] || !seen[other.name] {
		t.Fatal("concurrent reports lost a source")
	}
}

// Cancel precisely when inspecting the database inventory on a live connection.
type stopClusterInventory struct{ cancel context.CancelFunc }

func (s stopClusterInventory) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "datistemplate") {
		s.cancel()
	}
	return ctx
}

func (stopClusterInventory) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPG19ClusterScopeCancelledInventory(t *testing.T) {
	d, _ := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	cfg := d.cfg.Copy()
	cfg.ConnConfig.Tracer = stopClusterInventory{cancel}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open inventory cancellation fixture")
	}
	defer pool.Close()
	rep, err := Run(ctx, pool, Target{Major: 19}, Options{})
	if !errors.Is(err, context.Canceled) || len(rep.Checks) != 0 || rep.Database != "" {
		t.Fatalf("cancelled inventory returned %d checks, err=%v", len(rep.Checks), err)
	}
}
