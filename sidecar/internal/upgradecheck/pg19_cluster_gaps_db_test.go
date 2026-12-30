package upgradecheck

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Use real savepoint errors on a single snapshot. A missing routine scan
// and a missing inventory have different effects on the coverage counts.
func TestPG19ClusterScopeReadGaps(t *testing.T) {
	d, other := clusterSources(t)
	if d.major < 19 {
		db := pgx.Identifier{other.name}.Sanitize()
		other.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on")
	}
	// PG19 exercises only the catalog readers. The public path rejects 19 to 19.
	tx, in := proofInput(t, d)
	local := check{"U6", "Settings", checkSettings}
	for _, tc := range []struct {
		name, missing       string
		inventory, defaults bool
		checked             int
	}{
		{"inventory", clusterInventorySQL, false, true, 1},
		{"defaults", siblingDefaultsSQL, true, false, 1},
		{"routines", routineSettingsSQL, true, true, 0},
		{"files", fileSettings19SQL, true, true, 1},
	} {
		q := missingCatalog{tx, tc.missing}
		c, err := runOne(d.ctx, q, local, in)
		if err != nil {
			t.Fatalf("local query after %s: %v", tc.name, err)
		}
		coverage := clusterSettings(d.ctx, q, in, Report{Checks: []Check{c}})
		if coverage == nil || !coverage.Incomplete ||
			(coverage.DatabasesRequired != nil) != tc.inventory ||
			coverage.DefaultsComplete != tc.defaults || coverage.RoutinesChecked != tc.checked {
			t.Fatalf("missing %s lost independent coverage: %+v", tc.name, coverage)
		}
		checkClusterGap(t, coverage, d.major < 19 && tc.defaults)
	}
	var live int
	if err := tx.QueryRow(d.ctx, "SELECT 27").Scan(&live); err != nil || live != 27 {
		t.Fatalf("source snapshot unusable after missing catalog: %d, %v", live, err)
	}
}

func checkClusterGap(t *testing.T, c *ClusterSettings, blocked bool) {
	t.Helper()
	if strings.Contains(c.Reason, "fixture_missing") || !strings.Contains(c.Reason, "database") {
		t.Fatalf("incomplete check needs an actionable summary: %s", c.Reason)
	}
	if blocked {
		if c.Total != 1 || c.Status != Block || len(c.Rows) != 1 ||
			c.Rows[0].Name != "escape_string_warning" || c.Rows[0].Count != 1 {
			t.Fatalf("lost a confirmed sibling blocker alongside a gap: %+v", c)
		}
	} else if c.Total != 0 || c.Status != Unknown || len(c.Rows) != 0 {
		t.Fatalf("fabricated result after a failed read: %+v", c)
	}
}

func TestPG19ClusterScopeGroupAndReset(t *testing.T) {
	d, other := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	extra := newDBOn(t, testdb.ExclusiveDatabase(t, "another"), "")
	for _, sibling := range []liveDB{other, extra} {
		db := pgx.Identifier{sibling.name}.Sanitize()
		sibling.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on")
	}
	c := runCluster(t, d, Block, clusterHit{"escape_string_warning", 2})
	var expected int
	err := d.pool.QueryRow(d.ctx, `SELECT count(*) FROM pg_catalog.pg_database
		WHERE datname <> 'template0'`).Scan(&expected)
	if err != nil || expected < 4 || *c.Required != expected {
		t.Fatalf("expected %d databases including templates, got %d, err=%v",
			expected, *c.Required, err)
	}
	db := pgx.Identifier{extra.name}.Sanitize()
	extra.exec(t, "ALTER DATABASE "+db+" RESET escape_string_warning")
	runCluster(t, d, Block, clusterHit{"escape_string_warning", 1})
	if d.major < 16 {
		extra.exec(t, "ALTER DATABASE "+db+" SET force_parallel_mode=on")
		runCluster(t, d, Block, clusterHit{"escape_string_warning", 1},
			clusterHit{"force_parallel_mode", 1})
	}
}
