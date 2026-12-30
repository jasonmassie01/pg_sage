package upgradecheck

import (
	"strings"
	"testing"
)

// Each scan is a separate snapshot of a private database. No shared state or
// concurrent mutation. A PG19 server exercises local catalog compatibility only.
func TestPG19NamedLibc(t *testing.T) {
	d := newDB(t, "ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'")
	d.exec(t, "CREATE SCHEMA east", "CREATE SCHEMA west",
		"CREATE COLLATION east.binary_sort (provider=libc, locale='C')",
		`CREATE COLLATION east."Orders" (provider=libc, locale='en_US.utf8')`,
		`CREATE TABLE east.names (id int PRIMARY KEY, n text COLLATE east."Orders")`,
		"CREATE INDEX current_key ON east.names(n)")
	t.Run("current", func(t *testing.T) {
		c, b := truthTextBrief(t, d)
		if c.Status != Pass || c.Incomplete || c.Total != 0 || len(c.Rows) != 0 ||
			b.CollationReindex.DriftTotal != 0 || b.CollationReindex.Total != 0 {
			t.Fatalf("unaffected catalog: %+v / %+v", c, b.CollationReindex)
		}
	})
	d.exec(t, `CREATE COLLATION west."Orders"
        (provider=libc, locale='en_US.utf8', version='0.0')`,
		`CREATE TABLE west.names (id int PRIMARY KEY, n text COLLATE west."Orders")`,
		"CREATE INDEX stale_key ON west.names(n)")
	actual := verifyLibcFixture(t, d)
	t.Run("connected", func(t *testing.T) {
		c, b := truthTextBrief(t, d)
		verifyLibcCheck(t, c, actual)
		re := b.CollationReindex
		want := CollationDrift{Kind: "collation", Name: `west."Orders"`,
			Recorded: "0.0", Actual: actual}
		if re.DriftTotal != 1 || len(re.Drift) != 1 || re.Drift[0] != want ||
			re.Total != 1 || len(re.Items) != 1 || re.Items[0].Index != "west.stale_key" ||
			re.Items[0].Table != "west.names" || !re.InventoryComplete {
			t.Errorf("expected one changed collation and its B-tree: %+v", re)
		}
	})
	if d.major < 19 {
		t.Run("copy", func(t *testing.T) { verifyLibcCopy(t, d, actual) })
	}
}

func verifyLibcFixture(t *testing.T, d liveDB) string {
	t.Helper()
	const q = `SELECT e.collversion, w.collversion, pg_collation_actual_version(w.oid)
    FROM pg_catalog.pg_collation e, pg_catalog.pg_collation w
    WHERE e.oid = 'east."Orders"'::regcollation AND w.oid = 'west."Orders"'::regcollation
      AND e.collprovider = 'c' AND w.collprovider = 'c'
      AND e.collversion = pg_collation_actual_version(e.oid)`
	var current, stale, actual string
	if err := d.pool.QueryRow(d.ctx, q).Scan(&current, &stale, &actual); err != nil ||
		current != actual || stale != "0.0" || actual == "" || actual == stale {
		t.Fatalf("libc versions current=%q stale=%q actual=%q: %v", current, stale, actual, err)
	}
	return actual
}

func verifyLibcCheck(t *testing.T, c Check, actual string) {
	t.Helper()
	if c.ID != "U5" || c.Status != Warn || c.Incomplete || c.SQLState != "" ||
		c.Total != 1 || c.Totals["collation"] != 1 || len(c.Rows) != 1 ||
		!strings.Contains(c.Reason, "REFRESH VERSION") {
		t.Errorf("expected U5 to warn only on stale libc: %+v", c)
		return
	}
	r := c.Rows[0]
	if r["kind"] != "collation" || r["name"] != "Orders" || r["qualified"] != `west."Orders"` ||
		r["recorded"] != "0.0" || r["actual"] != actual {
		t.Errorf("lost the changed sort order or versions: %+v", r)
	}
}

func verifyLibcCopy(t *testing.T, d liveDB, actual string) {
	t.Helper()
	tx, in := currentCatalog(t, d)
	id := copyServer{Version: in.src.versionNum}
	c, err := readCopyText(d.ctx, tx, copyDB{Name: d.name}, id)
	if err != nil || c == nil {
		t.Fatalf("copy text check: %+v, %v", c, err)
	}
	verifyLibcCheck(t, *c, actual)
	// Only the other members and shared checks are synthetic.
	r := planSample(t, func(n int, s *copySnapshot) error {
		if n == 4 {
			s.Text = c
		}
		return nil
	})
	if r.Status != Warn || !r.Complete {
		t.Errorf("expected a complete runbook requiring review: %s, %s", r.Status, r.Summary)
	}
}
