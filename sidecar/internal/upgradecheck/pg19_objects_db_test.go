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

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The wire shape and seven original entries are public compatibility constraints.
func objectWire(t *testing.T, r Report) *Check {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Extra *Check `json:"pg19_objects"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report.Extra
}

func objectReport(t *testing.T, d liveDB, target Target) Report {
	t.Helper()
	got, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil || len(got.Checks) != 7 || got.Database != d.name {
		t.Fatalf("lost existing checks: %v %+v", err, got)
	}
	return got
}

func objectSource(t *testing.T) (liveDB, bool) {
	t.Helper()
	testdb.SkipUnlessLive(t)
	d := newDBOn(t, testdb.Exclusive(t, "isolate upgrade catalog changes"), "")
	if d.major < 19 {
		return d, true
	}
	got, err := Run(d.ctx, d.pool, Target{Major: 19}, Options{})
	if !errors.Is(err, ErrInvalidTarget) || len(got.Checks) != 0 || objectWire(t, got) != nil {
		t.Fatalf("planned same-major upgrade: %v %+v", err, got)
	}
	return d, false
}

func requireObjects(t *testing.T, d liveDB, want Status, count int, words ...string) {
	t.Helper()
	r := objectReport(t, d, Target{Major: 19})
	got := objectWire(t, r)
	if got == nil || got.ID != "pg19_objects" || got.Incomplete || got.SQLState != "" ||
		got.Status != want || got.Total != count || len(got.Rows) != min(count, MaxRows) ||
		got.Rows == nil || got.Reason == "" {
		t.Fatalf("wanted %v with %d risks, got %+v", want, count, got)
	}
	for _, w := range words {
		if !strings.Contains(got.Reason, w) {
			t.Errorf("operator needs %q in %q", w, got.Reason)
		}
	}
}

const (
	toBytes = "CREATE CAST (uuid AS bytea) WITH FUNCTION pg_catalog.uuid_send(uuid)"
	toUUID  = "CREATE CAST (bytea AS uuid) WITH INOUT"
)

func TestPG19ObjectsCastAndBrief(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	d.exec(t, toBytes, toUUID)
	requireObjects(t, d, Block, 2, "uuid", "bytea", "restore", "copy")
	for _, method := range []string{Logical, BlueGreen} {
		got := objectReport(t, d, Target{Major: 19, Method: method})
		if c := objectWire(t, got); c != nil {
			t.Fatalf("wrong method %s: %+v", method, c)
		}
	}
	if d.major < 18 && objectWire(t, objectReport(t, d, Target{Major: 18})) != nil {
		t.Fatal("a target of 18 must not receive 19-only blockers")
	}
	b, err := BuildBrief(d.ctx, d.pool, Target{Major: 19}, BriefOptions{})
	if err != nil || len(b.Checklist) != 7 ||
		!strings.Contains(b.Checklist[0].Detail, "pg19_objects") {
		t.Fatalf("brief did not put the object block first: %v %+v", err, b.Blockers)
	}
	for _, item := range b.Blockers.Items {
		if item.Check == "pg19_objects" && item.Total == 2 &&
			strings.Contains(item.Reason, "bytea") && item.Title != "" {
			return
		}
	}
	t.Fatalf("lost the confirmed casts %+v", b.Blockers)
}

func TestPG19ObjectsNetwork(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	d.exec(t, "CREATE SCHEMA net", "CREATE EXTENSION btree_gist WITH SCHEMA net",
		"CREATE TABLE n(i int, a inet, b cidr)",
		"CREATE INDEX valid_native ON n USING gist(a inet_ops)")
	requireObjects(t, d, Pass, 0)
	d.exec(t, "CREATE INDEX secondary_key ON n USING gist(i, a, b)")
	requireObjects(t, d, Block, 1, "btree_gist", "inet_ops")
	d.exec(t, "CREATE INDEX additional ON n USING gist(b)", toUUID)
	requireObjects(t, d, Block, 3, "uuid", "btree_gist")
}

func TestPG19ObjectsLimit(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	// All names and statements here are a fixed server-side extension fixture.
	d.exec(t, "CREATE EXTENSION btree_gist", "CREATE TABLE net(a inet)", toBytes,
		`DO $$
		  BEGIN
		    FOR j IN 1..50 LOOP
		      EXECUTE format('CREATE INDEX %I ON net USING gist(a)', 'test_gist_' || j);
		    END LOOP;
		  END $$`)
	requireObjects(t, d, Block, 51, "uuid", "btree_gist")
	got := objectWire(t, objectReport(t, d, Target{Major: 19}))
	if got.Totals["cast"] != 1 || got.Totals["btree_gist"] != 50 {
		t.Fatalf("cap changed totals: %+v", got.Totals)
	}
}

func TestPG19ObjectsClusterAndDaily(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	m := NewMonitor(d.pool, MonitorOptions{Due: func(int, time.Time) bool { return true }})
	d.exec(t, toUUID)
	f, seen, err := m.DetectObserved(d.ctx)
	id := checkIdentityKey(Report{SourceMajor: d.major,
		Target: Target{Major: 19, Method: PGUpgrade}}, "pg19_objects")
	if err != nil || !slices.Contains(seen[Category], id) {
		t.Fatalf("no daily identity: %v %v", err, seen)
	}
	found := 0
	for _, got := range f {
		if got.ObjectIdentifier == id {
			found++
			if got.RecommendedSQL != "" || got.RollbackSQL != "" || got.Severity != "warning" ||
				!strings.Contains(got.Recommendation, "bytea") {
				t.Fatalf("expected advisory cast warning: %+v", got)
			}
		}
	}
	if found != 1 {
		t.Fatalf("wanted a single daily warning, got %d", found)
	}
}

func TestPG19ObjectsDatabaseAndEncoding(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	// PostgreSQL does not accept a bind parameter for a CREATE DATABASE name.
	name := "astra\rbreak\n" + randomSuffix(t)
	id := pgx.Identifier{name}.Sanitize()
	d.exec(t, "CREATE DATABASE "+id+" TEMPLATE template0 ENCODING 'MULE_INTERNAL' "+
		"LC_CTYPE 'C' LC_COLLATE 'C'")
	t.Cleanup(func() { d.exec(t, "DROP DATABASE "+id) })
	requireObjects(t, d, Block, 2, "MULE_INTERNAL", "line break", "database")
	r := objectWire(t, objectReport(t, d, Target{Major: 19}))
	if strings.ContainsAny(r.Reason, "\n\r") {
		t.Fatalf("a database name broke the message: %q", r.Reason)
	}
}

func TestPG19ObjectsCancelAndSeparate(t *testing.T) {
	first, ok := objectSource(t)
	if !ok {
		return
	}
	second := newDBOn(t, first.cfg.ConnString(), "")
	first.exec(t, toBytes)
	ctx, cancel := context.WithCancel(first.ctx)
	cancel()
	target := Target{Major: 19}
	got, err := Run(ctx, first.pool, target, Options{})
	if !errors.Is(err, context.Canceled) || objectWire(t, got) != nil {
		t.Fatalf("cancelled check was usable: %v", err)
	}
	type result struct {
		r   Report
		err error
	}
	ch := make(chan result, 2)
	for _, d := range []liveDB{first, second} {
		go func() {
			r, err := Run(d.ctx, d.pool, target, Options{})
			ch <- result{r, err}
		}()
	}
	expected := map[string]Status{first.name: Block, second.name: Pass}
	for range 2 {
		out := <-ch
		got := objectWire(t, out.r)
		if out.err != nil || got == nil || got.Status != expected[out.r.Database] {
			t.Fatalf("wrong source result: %v %+v", out.err, got)
		}
		delete(expected, out.r.Database)
	}
}
