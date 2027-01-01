package upgradecheck

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Use the actual PostgreSQL catalog expressions and savepoints against fixture
// identities. The separate physical rehearsals exercise real source databases.
type reservedCatalog struct {
	pgx.Tx
	ids   []uint32
	names []string
}

func (q reservedCatalog) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = tx
	return q, nil
}

func (q reservedCatalog) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	const dbs = `(SELECT oid, db::name AS datname, true AS datallowconn,
		-1 AS datconnlimit, false AS datistemplate, 6 AS encoding
		FROM ROWS FROM (pg_catalog.unnest($2::oid[]), pg_catalog.unnest($3::text[]))
		AS fixture(oid, db)) AS pg_database`
	if strings.Contains(sql, "pg_catalog.pg_database") {
		sql = strings.Replace(sql, "pg_catalog.pg_database", dbs, 1)
		args = append(args, q.ids, q.names)
	}
	return q.Tx.Query(ctx, pre19CatalogSQL(sql), args...)
}

func requireReservedRead(t *testing.T, c *Check, want bool) {
	t.Helper()
	data, err := json.Marshal(c)
	var saved struct {
		Checked bool `json:"database_oid_checked"`
	}
	if c == nil || err != nil || json.Unmarshal(data, &saved) != nil || saved.Checked != want {
		t.Fatalf("expected database OID evidence marker %t in %s", want, data)
	}
}

func requireReservedAction(t *testing.T, text, name string) {
	t.Helper()
	if !strings.Contains(text, strconv.Quote(name)) || strings.ContainsAny(text, "\r\n") {
		t.Errorf("expected one line naming %q in %q", name, text)
	}
	lower := strings.ToLower(text)
	for _, term := range []string{"oid 5", "postgres", "operator", "review", "fresh copy",
		"rehears", "pg_upgrade"} {
		if !strings.Contains(lower, term) {
			t.Errorf("missing %q in %q", term, text)
		}
	}
	for _, term := range []string{"drop database", "alter database", "no blockers"} {
		if strings.Contains(lower, term) {
			t.Errorf("unsafe guidance in %q", text)
		}
	}
}

func TestPG19ReservedDatabaseConnected(t *testing.T) {
	t.Parallel()
	q := reservedCatalog{databaseStateSnapshot(t), []uint32{5, 16384},
		[]string{"original_database", "postgres"}}
	for major := 15; major <= 18; major++ {
		in := stateInput19()
		in.src.major = major
		c := objects19(t.Context(), q, in)
		want := Row{"kind": "database_oid", "object": strconv.Quote(q.names[0]), "oid": "5"}
		if c == nil || c.Status != Block || c.Incomplete || c.SQLState != "" ||
			c.Total != 1 || !maps.Equal(c.Totals, map[string]int{"database_oid": 1}) ||
			len(c.Rows) != 1 || !maps.Equal(c.Rows[0], want) || !c.DatabaseStateChecked {
			t.Fatalf("PG%d missed the restore conflict or blamed the replacement: %+v", major, c)
		}
		requireReservedRead(t, c, true)
		requireReservedAction(t, c.Reason, q.names[0])
		r := truthReport(Check{}, PGUpgrade)
		r.PG19Objects = c
		b := newBrief(r, briefFacts{}, BriefOptions{})
		if len(b.Blockers.Items) != 1 || b.Blockers.Items[0].Check != objects19Key ||
			b.Blockers.Items[0].Total != 1 || b.Checklist[0].Owner != "operator" {
			t.Fatalf("summary omitted the conflict: %+v", b.Blockers)
		}
		requireReservedAction(t, b.Checklist[0].Detail, q.names[0])
		fs := Findings(r)
		if len(fs) != 1 || fs[0].RecommendedSQL != "" || fs[0].Severity != "warning" {
			t.Fatalf("wrong advisory finding: %+v", fs)
		}
		requireReservedAction(t, fs[0].Recommendation, q.names[0])
	}
}

func TestPG19ReservedDatabaseReadFailure(t *testing.T) {
	t.Parallel()
	q := reservedCatalog{databaseStateSnapshot(t), []uint32{5, 16384},
		[]string{"original_database", "postgres"}}
	for _, tc := range []struct {
		missing string
		status  Status
		known   int
	}{
		{"'postgres'", Unknown, 0}, {"pg_catalog.pg_cast", Block, 1},
	} {
		c := objects19(t.Context(), missingCatalog{q, tc.missing}, stateInput19())
		if c == nil || c.Status != tc.status || !c.Incomplete || c.SQLState != "42P01" ||
			c.Total != tc.known || !c.DatabaseStateChecked || strings.Contains(c.Reason, "fixture_") {
			t.Fatalf("missing %s, lost independent evidence: %+v", tc.missing, c)
		}
		requireReservedRead(t, c, tc.known == 1)
		if tc.known == 1 {
			requireReservedAction(t, c.Reason, q.names[0])
		} else if !strings.Contains(strings.ToLower(c.Reason), "oid") {
			t.Errorf("unexplained OID check gap: %+v", c)
		}
	}
}

func TestPG19ReservedDatabaseControls(t *testing.T) {
	t.Parallel()
	tx := databaseStateSnapshot(t)
	for _, tc := range []struct {
		major int
		ids   []uint32
		names []string
		want  Status
	}{
		{18, []uint32{5}, []string{"old_database"}, Block},
		{17, []uint32{5}, []string{"POSTGRES"}, Block},
		{16, []uint32{5}, []string{"postgres "}, Block},
		{15, []uint32{5}, []string{"postgres"}, Pass},
		{14, []uint32{13845, 16384}, []string{"old_database", "postgres"}, Pass},
		{14, []uint32{13845}, []string{"old_database"}, Pass},
		{18, []uint32{16384}, []string{"postgres"}, Pass},
		{18, []uint32{5, 16385}, []string{"postgres", "renamed_user_database"}, Pass},
		{18, []uint32{6}, []string{"renamed_user_database"}, Pass},
		{18, []uint32{}, []string{}, Pass},
	} {
		in := stateInput19()
		in.src.major = tc.major
		c := objects19(t.Context(), reservedCatalog{tx, tc.ids, tc.names}, in)
		if c == nil || c.Incomplete || c.Status != tc.want || (c.Total == 0) != (tc.want == Pass) {
			t.Fatalf("unexpected object verdict for %+v: %+v", tc, c)
		}
		requireReservedRead(t, c, true)
		o, s := reservedFixture(tc.ids, tc.names, tc.major)
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			part := s
			if !q.Inventory {
				part.DB = q.DB
			}
			return part, nil
		})
		if !r.Complete || r.Status != tc.want || r.Blockers != 0 {
			t.Fatalf("unexpected inventory verdict for %+v: %+v", tc, r)
		}
		if tc.want == Block {
			requireReservedAction(t, c.Reason, tc.names[0])
			requireReservedAction(t, r.Summary(), tc.names[0])
		}
	}
}

func TestPG19ReservedDatabaseScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to int
		method   string
	}{
		{13, 19, PGUpgrade}, {19, 19, PGUpgrade}, {17, 18, PGUpgrade},
		{18, 19, Logical}, {18, 19, BlueGreen}, {18, 20, PGUpgrade},
	} {
		in := input{src: source{major: tc.from}, target: Target{Major: tc.to, Method: tc.method}}
		if c := objects19(t.Context(), nil, in); c != nil {
			t.Errorf("unexpected check outside physical PG19: %+v", c)
		}
	}
}
