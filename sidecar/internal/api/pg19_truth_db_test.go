package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// Exercise the real catalog and response writer. No upgrade checks or stored
// plan are appropriate when the available major equals the source.
func TestPG19TruthCurrentProviderLimit(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "offered"))
	if err != nil {
		t.Fatal("cannot open provider fixture")
	}
	defer pool.Close()
	var major int
	err = pool.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int/10000").
		Scan(&major)
	if err != nil {
		t.Fatalf("source version: %v", err)
	}
	f := &fakeBrief{}
	d := briefDeps(f)
	d.pool = func(string) (*pgxpool.Pool, error) { return pool, nil }
	d.build = upgradecheck.BuildBrief
	d.options = func(context.Context, string, *pgxpool.Pool) upgradecheck.BriefOptions {
		return upgradecheck.BriefOptions{NewestOfferedMajor: major}
	}
	code, body, _ := getBrief(t, d, "prod", "")
	var view struct {
		Newest    int                          `json:"newest_major"`
		Community int                          `json:"community_major"`
		Offered   int                          `json:"newest_offered_major"`
		Stored    bool                         `json:"stored"`
		Checklist []upgradecheck.ChecklistStep `json:"checklist"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil ||
		view.Newest != major || view.Offered != major || view.Community != 19 ||
		view.Stored || f.stores != 0 || len(view.Checklist) != 0 {
		t.Errorf("current PG%d provider cap: status=%d parsed=%+v stores=%d",
			major, code, view, f.stores)
	}
}
