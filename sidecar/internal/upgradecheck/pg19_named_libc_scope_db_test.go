package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A database using ICU (PG15+) can also have named libc collations. Keep
// the existing ICU evidence on methods and versions outside this rehearsal.
func TestPG19NamedLibcScope(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, "CREATE COLLATION public.icu_old (provider=icu, locale='en', version='0.0')",
		`CREATE COLLATION public.libc_old
        (provider=libc, locale='en_US.utf8', version='0.0')`)
	tx, in := proofInput(t, d)
	for _, tc := range []struct {
		src  int
		tgt  Target
		want int
	}{
		{14, Target{Major: 19}, 2},
		{18, Target{Major: 19, Method: PGUpgrade}, 2},
		{17, Target{Major: 18, Method: PGUpgrade}, 1},
		{18, Target{Major: 19, Method: Logical}, 1},
		{18, Target{Major: 19, Method: BlueGreen}, 1},
	} {
		probe := in
		probe.src.major, probe.target = tc.src, tc.tgt
		c, err := checkCollations(d.ctx, tx, probe)
		if err != nil || c.Status != Warn || c.Incomplete || c.Total != tc.want ||
			c.Totals["collation"] != tc.want || len(c.Rows) != tc.want ||
			c.Rows[0]["qualified"] != "public.icu_old" ||
			(tc.want == 2 && c.Rows[1]["qualified"] != "public.libc_old") {
			t.Errorf("PG%d to %+v: %+v %v", tc.src, tc.tgt, c, err)
		}
	}
	verifyNamedLibcDestination(t, d, tx, in.src)
	verifyForeignEncoding(t, d, tx, in)
	gap := expectPartial(t, d, tx, in, check{"U5", "Text", checkCollations},
		"pg_catalog.pg_collation_actual_version", Unknown)
	if !gap.Incomplete || gap.Total != 0 || !strings.Contains(gap.Reason, "collation evidence") {
		t.Errorf("unreadable versions reported as clean: %+v", gap)
	}
}

func verifyNamedLibcDestination(t *testing.T, d liveDB, tx pgx.Tx, src source) {
	t.Helper()
	// Only PG19 exercises the destination catalog natively. Earlier servers
	// supply their own catalog and a synthetic transition.
	src.major = 19
	move := VersionChange{Old: 170012, New: 190000}
	re, err := destinationText(d.ctx, tx, src, move)
	if err != nil || re == nil || !re.InventoryComplete || re.DriftTotal != 2 ||
		len(re.Drift) != 2 || re.Drift[0].Name != "public.icu_old" ||
		re.Drift[1].Name != "public.libc_old" || len(re.Items) != 0 {
		t.Errorf("lost post-upgrade named versions: %+v %v", re, err)
	}
}

// CREATE COLLATION binds a new libc definition to the current encoding.
// Project a different one for the same real versioned row without altering
// any system catalog. Keep the live ICU row as a positive control.
type otherEncoding struct{ pgx.Tx }

func (q otherEncoding) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return otherEncoding{tx}, nil
}

func (q otherEncoding) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	const projection = `FROM (
    SELECT oid, collname, collnamespace, collprovider, collversion,
      CASE WHEN collprovider = 'c' THEN pg_catalog.pg_char_to_encoding('LATIN1')
           ELSE collencoding END AS collencoding
    FROM pg_catalog.pg_collation
  ) c`
	if sql == icuCollationSQL {
		sql = strings.Replace(sql, "FROM pg_catalog.pg_collation c", projection, 1)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func verifyForeignEncoding(t *testing.T, d liveDB, tx pgx.Tx, in input) {
	t.Helper()
	c, err := checkCollations(d.ctx, otherEncoding{tx}, in)
	if err != nil || c.Status != Warn || c.Incomplete || c.Total != 1 ||
		c.Totals["collation"] != 1 || len(c.Rows) != 1 || c.Rows[0]["qualified"] != "public.icu_old" {
		t.Errorf("foreign sort order must leave only ICU evidence: %+v %v", c, err)
	}
}
