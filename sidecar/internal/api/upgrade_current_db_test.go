package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// The offered ceiling is synthetic. The database and version come from the real
// server. No concurrent store test here because no write is allowed on either path.
func TestUpgradeBriefBeyondOffer(t *testing.T) {
	pool := testdb.PoolFor(t, testdb.CreateDatabase(t, "brief_ceiling"))
	var version int
	const read = "SELECT current_setting('server_version_num')::int"
	if err := pool.QueryRow(t.Context(), read).Scan(&version); err != nil {
		t.Fatal(err)
	}
	major := version / 10000
	f := &fakeBrief{}
	deps := briefDeps(f)
	deps.pool = func(string) (*pgxpool.Pool, error) { return pool, nil }
	deps.provider = func(string) string { return "rds" }
	deps.build = upgradecheck.BuildBrief
	deps.options = func(context.Context, string, *pgxpool.Pool) upgradecheck.BriefOptions {
		return upgradecheck.BriefOptions{NewestOfferedMajor: major - 1}
	}
	code, body, _ := getBrief(t, deps, "prod", "")
	var view upgradeBriefView
	if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil ||
		view.RequestedDatabase != "prod" || view.Source.VersionNum != version ||
		view.Target.Major != major || view.Source.Major != major ||
		view.NewestMajor != major-1 || view.NewestOfferedMajor != major-1 ||
		view.CommunityMajor != 19 || view.Provider != "rds" || len(view.Checklist) != 0 ||
		view.Hash != "" || view.Stored || f.stores != 0 {
		t.Errorf("want current PG%d with no proposal, got %d %s stores=%d",
			major, code, body, f.stores)
	}
	for _, target := range []int{major - 1, major} {
		code, body, _ = getBrief(t, deps, "prod", "target_major="+strconv.Itoa(target))
		if code != http.StatusBadRequest || f.stores != 0 || !strings.Contains(body, "target_major") {
			t.Errorf("explicit target PG%d returned %d %s, stores=%d", target, code, body, f.stores)
		}
	}
}
