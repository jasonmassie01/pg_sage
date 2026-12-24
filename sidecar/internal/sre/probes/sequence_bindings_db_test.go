package probes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Each run owns a disposable schema. The statements inspect one catalog snapshot,
// with no shared Go state. Invalid slices, keep-list limits, denied and empty reads
// are exercised by the existing slice, keep and scale cases.
func TestSequenceRunwayMatchesForeignKeyPositionsWithinSlices(t *testing.T) {
	pool, ctx := livePool(t)
	sch := sliceFixture(t, ctx, pool, 4)
	ddl := strings.ReplaceAll(`
CREATE SEQUENCE S.ticket CYCLE;
CREATE TABLE S.parent(id bigint PRIMARY KEY DEFAULT nextval('S.ticket'), site int,
    UNIQUE(id,site));
CREATE TABLE S.child(site int, ticket smallint,
    FOREIGN KEY(ticket,site) REFERENCES S.parent(id,site));
CREATE TABLE S.settings(version integer);
CREATE SEQUENCE S.revision INCREMENT -1 CYCLE OWNED BY S.settings.version;
SELECT setval('S.ticket',32000), setval('S.revision',-2100000000);`,
		"S.", pgx.Identifier{sch}.Sanitize()+".")
	if _, err := pool.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	found := map[string]SequenceRunway{}
	for i := 0; i < 4; i++ {
		args := Args{Slice: i, Slices: 4, Keep: []string{sch + ".ticket", sch + ".revision"}}
		res := catalogRun(t, ctx, pool, SequenceRunwayProbe, args)
		if res.Status != StatusOK {
			t.Fatalf("slice %d = %s/%s", i, res.Status, res.Reason)
		}
		for name, row := range sequencesIn(t, res, sch) {
			if _, dup := found[name]; dup {
				t.Fatalf("listed %s in multiple slices", name)
			}
			found[name] = row
		}
	}
	ticket, rev := found["ticket"], found["revision"]
	if ticket.OwnerColumn != sch+".child.ticket" || ticket.Cycle || ticket.Limit != 32767 ||
		ticket.LastValue != 32000 {
		t.Fatalf("default on a key should carry its narrow reference: %+v", ticket)
	}
	if rev.OwnerColumn != sch+".settings.version" || !rev.Cycle || rev.Limit != -2147483648 ||
		rev.LastValue != -2100000000 {
		t.Fatalf("descending non-key should retain CYCLE and its own lower limit: %+v", rev)
	}
}

type sequencePlanNode struct {
	Relation string `json:"Relation Name"`
	Loops    int64  `json:"Actual Loops"`
	Index    string `json:"Index Cond"`
	Recheck  string `json:"Recheck Cond"`
	Plans    []sequencePlanNode
}

func (n sequencePlanNode) checkDependencyReads(t *testing.T, total int64) int {
	t.Helper()
	count := 0
	if n.Relation == "pg_depend" {
		count++
		if n.Loops <= 0 || n.Loops >= total ||
			!strings.Contains(n.Index+n.Recheck, "objid = ") {
			t.Errorf("want grouped reads by sequence OID, got %d loops for %d sequences (%s%s)",
				n.Loops, total, n.Index, n.Recheck)
		}
	}
	for _, child := range n.Plans {
		count += child.checkDependencyReads(t, total)
	}
	return count
}

// Wall time depends on the host. Check the work too: both dependency indexes must
// be keyed and neither should be restarted separately for every sequence.
func TestSequenceRunwayBatchesBothDependencyReads(t *testing.T) {
	pool, ctx := livePool(t)
	sch := sliceFixture(t, ctx, pool, 256)
	// A serial column requires both paths. Without a default, PostgreSQL can
	// find an empty pg_attrdef first and skip the second probe entirely.
	table := pgx.Identifier{sch, "bound"}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE TABLE "+table+" (id bigserial)"); err != nil {
		t.Fatal(err)
	}
	var raw string
	const plan = "EXPLAIN (ANALYZE, TIMING OFF, FORMAT JSON) "
	if err := pool.QueryRow(ctx, plan+sequenceRunwaySQL,
		SequenceTopN+MaxSequenceKeep+1, 0, 0, []string{}).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan sequencePlanNode }
	if err := json.Unmarshal([]byte(raw), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("plan count %d, error %v", len(plans), err)
	}
	if seen := plans[0].Plan.checkDependencyReads(t, catalogSequences(t, ctx, pool)); seen != 2 {
		t.Fatalf("found %d dependency scans, want owner and default", seen)
	}
}

func TestSequenceRunwaySkipsUnusedDependenciesInFullSlices(t *testing.T) {
	pool, ctx := livePool(t)
	sch := sliceFixture(t, ctx, pool, 1)
	q := pgx.Identifier{sch}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE TABLE "+q+".events (id bigserial)"); err != nil {
		t.Fatal(err)
	}
	// Inspect the actual input to the shared dependency walker. A never-used
	// sequence still counts towards coverage, but has no binding to report.
	prefix, _, ok := strings.Cut(sequenceRunwaySQL, ", batches AS MATERIALIZED")
	if !ok {
		t.Fatal("missing counter batches")
	}
	const ids = `
SELECT count(*) FROM counter_input
WHERE seqrelid=$1::text::regclass AND $1::text=ANY($4::text[])`
	name := sch + ".events_id_seq"
	for _, want := range []int64{0, 1} {
		if want == 1 {
			if _, err := pool.Exec(ctx, "INSERT INTO "+q+".events DEFAULT VALUES"); err != nil {
				t.Fatal(err)
			}
		}
		var count int64
		err := pool.QueryRow(ctx, prefix+ids, name, 0, 0, []string{name}).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("dependency input for %s = %d (%v), want %d", name, count, err, want)
		}
		res := catalogRun(t, ctx, pool, SequenceRunwayProbe, Args{Keep: []string{name}})
		c, err := SequenceCoverageOf(res)
		if err != nil || c.ScanCapped() || c.Total != catalogSequences(t, ctx, pool) {
			t.Fatalf("coverage = %+v (%v), want all sequences", c, err)
		}
		s, listed := sequencesIn(t, res, sch)["events_id_seq"]
		if listed != (want == 1) || (listed && (s.LastValue != 1 ||
			s.OwnerColumn != sch+".events.id")) {
			t.Fatalf("after %d inserts, got %+v (listed=%v)", want, s, listed)
		}
	}
}
