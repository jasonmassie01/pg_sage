package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// No concurrent writes. This exercises the user-facing launch path. The store
// concurrency test is TestBriefDB_ConcurrentStoreKeepsOneRow in upgradecheck.
func TestPG19UpgradeHTTPThroughCatalog(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "upgnineteen")
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var major int
	const version = "SELECT current_setting('server_version_num')::int / 10000"
	if err := pool.QueryRow(t.Context(), version).Scan(&major); err != nil {
		t.Fatal(err)
	}
	up := upgradeDeps(&fakeUpgrade{})
	up.pool = func(string) (*pgxpool.Pool, error) { return pool, nil }
	up.run = upgradecheck.Run
	code, body := getUpgrade(t, up, "database=prod&target_major=19")
	if major < 19 {
		var rep upgradecheck.Report
		if code != http.StatusOK || json.Unmarshal([]byte(body), &rep) != nil ||
			rep.SourceMajor != major || rep.Target.Major != 19 || rep.Target.Provider != "rds" {
			t.Fatalf("PG%d upgrade readiness = %d %s", major, code, body)
		}
		if u7, ok := rep.Check("U7"); !ok || u7.Status != upgradecheck.Unknown {
			t.Fatalf("PG19 RDS support must remain unknown, got %+v", u7)
		}
	} else if code != http.StatusBadRequest || !strings.Contains(body, "must be above") {
		t.Errorf("current PG%d cannot upgrade to 19: %d %s", major, code, body)
	}
	checkPG19Brief(t, pool, major)
}

func checkPG19Brief(t *testing.T, pool *pgxpool.Pool, major int) {
	t.Helper()
	f := &fakeBrief{}
	deps := briefDeps(f)
	deps.pool = func(string) (*pgxpool.Pool, error) { return pool, nil }
	deps.provider = func(string) string { return "self-managed" }
	deps.build = upgradecheck.BuildBrief
	code, body, _ := getBrief(t, deps, "prod", "")
	var view upgradeBriefView
	if code != http.StatusOK || json.Unmarshal([]byte(body), &view) != nil ||
		view.NewestMajor != 19 || view.RequestedDatabase != "prod" || view.Source.Major != major {
		t.Fatalf("PG%d default brief = %d %s", major, code, body)
	}
	if view.Target.Major != 19 || view.Target.Support.Ends != "2031-11-19" {
		t.Fatalf("wrong target or support: %+v", view.Target)
	}
	if major == 19 {
		if f.stores != 0 || view.Stored || len(view.Checklist) != 0 || view.Hash != "" {
			t.Fatalf("current version produced a plan: %+v, stores %d", view, f.stores)
		}
		code, body, _ = getBrief(t, deps, "prod", "target_major=19")
		if code != 400 || f.stores != 0 || !strings.Contains(body, "must be above") {
			t.Fatalf("explicit same-major brief = %d %s, stores %d", code, body, f.stores)
		}
		return
	}
	if f.stores != 1 || len(view.Checklist) == 0 || view.Hash == "" {
		t.Fatalf("PG%d default brief omitted its plan, stores %d", major, f.stores)
	}
}

func TestPG19UpgradeHTTPHonorsProviderCeiling(t *testing.T) {
	for _, tc := range []struct{ offered, newest int }{{0, 19}, {17, 17}, {18, 18}, {20, 19}} {
		f := &fakeBrief{}
		deps := briefDeps(f)
		deps.options = func(context.Context, string, *pgxpool.Pool) upgradecheck.BriefOptions {
			return upgradecheck.BriefOptions{NewestOfferedMajor: tc.offered}
		}
		code, body, _ := getBrief(t, deps, "prod", "")
		var view upgradeBriefView
		if code != 200 || json.Unmarshal([]byte(body), &view) != nil ||
			view.NewestMajor != tc.newest || f.opts.NewestOfferedMajor != tc.offered {
			t.Errorf("offer %d: %d %s, want ceiling %d", tc.offered, code, body, tc.newest)
		}
		code, _, _ = getBrief(t, deps, "prod", "target_major=20")
		if code != 400 || f.builds != 1 || f.stores != 1 {
			t.Errorf("future target got %d with %d builds and %d stores", code, f.builds, f.stores)
		}
	}
}
