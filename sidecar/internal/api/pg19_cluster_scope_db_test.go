package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// The upgradecheck package covers concurrent source checks. Use one isolated
// pair here to compare both HTTP handlers with the real MCP brief and storage.
func TestPG19ClusterScopeViews(t *testing.T) {
	testdb.SkipUnlessLive(t)
	base := testdb.Exclusive(t, "compare upgrade views with a sibling restore blocker")
	pool, err := pgxpool.New(t.Context(), base)
	if err != nil {
		t.Fatal("open upgrade view fixture")
	}
	defer pool.Close()
	var name string
	var major int
	err = pool.QueryRow(t.Context(), `SELECT current_database(),
		current_setting('server_version_num')::int / 10000`).Scan(&name, &major)
	if err != nil {
		t.Fatal(err)
	}
	if major >= 19 {
		checkPG19Brief(t, pool, major)
		return
	}
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	other, err := pgxpool.New(t.Context(), testdb.ExclusiveDatabase(t, "sibling"))
	if err != nil {
		t.Fatal("open sibling fixture")
	}
	defer other.Close()
	var sibling string
	if err := other.QueryRow(t.Context(), "SELECT current_database()").Scan(&sibling); err != nil {
		t.Fatal(err)
	}
	db := pgx.Identifier{sibling}.Sanitize()
	stmt := "ALTER DATABASE " + db + " SET escape_string_warning=on"
	if _, err := other.Exec(t.Context(), stmt); err != nil {
		t.Fatal(err)
	}
	checkClusterHTTP(t, pool, sibling)
	checkClusterMCP(t, pool, name, db)
}

func checkClusterHTTP(t *testing.T, pool *pgxpool.Pool, sibling string) {
	t.Helper()
	up := upgradeDeps(&fakeUpgrade{})
	up.pool = func(string) (*pgxpool.Pool, error) { return pool, nil }
	up.run = upgradecheck.Run
	code, body := getUpgrade(t, up, "database=prod&target_major=19")
	checkClusterResponse(t, code, body, sibling, false)
	deps := briefDeps(&fakeBrief{})
	deps.pool, deps.build = up.pool, upgradecheck.BuildBrief
	code, body, _ = getBrief(t, deps, "prod", "target_major=19")
	checkClusterResponse(t, code, body, sibling, true)
}

func checkClusterResponse(t *testing.T, code int, body, sibling string, brief bool) {
	t.Helper()
	var view struct {
		Cluster struct {
			Status     string `json:"status"`
			Total      int    `json:"total"`
			Incomplete bool   `json:"incomplete"`
			Checked    int    `json:"databases_checked_for_routines"`
			Required   int    `json:"databases_required"`
		} `json:"cluster_settings"`
		Blockers upgradecheck.BlockerSection  `json:"blockers"`
		Steps    []upgradecheck.ChecklistStep `json:"checklist"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil ||
		view.Cluster.Status != "block" || view.Cluster.Total != 1 || !view.Cluster.Incomplete ||
		view.Cluster.Checked != 1 || view.Cluster.Required < 3 || strings.Contains(body, sibling) ||
		!strings.Contains(body, "escape_string_warning") {
		t.Errorf("cluster coverage in HTTP %d, brief=%v: %+v", code, brief, view.Cluster)
	}
	if brief && (!slices.Contains(view.Blockers.Unknown, "cluster_settings") ||
		len(view.Steps) != 7 || !strings.Contains(view.Steps[0].Detail, "escape_string_warning") ||
		strings.Contains(strings.ToLower(body), upgradecheck.NoBlockersFound)) {
		t.Errorf("unsafe brief summary: %+v", view.Blockers)
	}
}

func checkClusterMCP(t *testing.T, pool *pgxpool.Pool, name, db string) {
	t.Helper()
	target := upgradecheck.Target{Major: 19, Provider: "self-managed"}
	first := mcpBrief(t, nil, name, pool, target)
	again := mcpBrief(t, nil, name, pool, target)
	if !first.Stored || first.BriefID == 0 || again.Stored || again.BriefID != first.BriefID ||
		len(first.Checklist) != 7 || !slices.Contains(first.Blockers.Unknown, "cluster_settings") ||
		!strings.Contains(first.Checklist[0].Detail, "escape_string_warning") {
		t.Fatalf("MCP failed to retain the sibling result: %+v", first.Blockers)
	}
	stmt := "ALTER DATABASE " + db + " RESET escape_string_warning"
	if _, err := pool.Exec(t.Context(), stmt); err != nil {
		t.Fatal(err)
	}
	last := mcpBrief(t, nil, name, pool, target)
	if !last.Stored || last.BriefID == first.BriefID || last.Hash == first.Hash ||
		len(last.Checklist) != 7 || !slices.Contains(last.Blockers.Unknown, "cluster_settings") ||
		strings.Contains(last.Checklist[0].Detail, "escape_string_warning") {
		t.Fatalf("correcting one sibling default lost the remaining gaps: %+v", last.Blockers)
	}
}
