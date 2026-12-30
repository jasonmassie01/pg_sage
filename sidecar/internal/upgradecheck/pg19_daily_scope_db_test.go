package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Run both checks against the same isolated catalog. TestPG19UpgradeMonitorScopeAndTransitions
// already checks concurrent detection on one day. Never confuse a partial scan with a fix.
func TestPG19DailyScope(t *testing.T) {
	d, other := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	now := at("2026-12-29")
	m := NewMonitor(d.pool, MonitorOptions{Now: func() time.Time { return now },
		Due: func(int, time.Time) bool { return true }})
	db := pgx.Identifier{other.name}.Sanitize()
	other.exec(t, "ALTER DATABASE "+db+" SET escape_string_warning=on")
	d.exec(t, toUUID)
	verifyDailyScope(t, m, d, "warning", 1)
	now = now.Add(24 * time.Hour)
	other.exec(t, "ALTER DATABASE "+db+" RESET escape_string_warning")
	verifyDailyScope(t, m, d, "info", 0)
}

func verifyDailyScope(t *testing.T, m *Monitor, d liveDB, severity string, count int) {
	t.Helper()
	f, observed, err := m.DetectObserved(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireObserved19(t, d.major, observed[Category])
	prefix := fmt.Sprintf("PostgreSQL %d to 19 via pg_upgrade: ", d.major)
	var got []string
	for _, v := range f {
		if !strings.HasPrefix(v.ObjectIdentifier, prefix) {
			t.Fatalf("wrong scope %v", v)
		}
		id := strings.TrimPrefix(v.ObjectIdentifier, prefix)
		got = append(got, id)
		if id != clusterKey {
			continue
		}
		if v.Detail["incomplete"] != true || v.Detail["total"] != count ||
			v.Severity != severity || v.RecommendedSQL != "" || v.RollbackSQL != "" ||
			!strings.Contains(v.Recommendation, "Routine settings checked") {
			t.Errorf("wrong scope or automated action %+v", v)
		}
		if count > 0 {
			totals, ok := v.Detail["totals"].(map[string]int)
			if !ok || totals["escape_string_warning"] != count ||
				!strings.Contains(v.Recommendation, "escape_string_warning") {
				t.Errorf("missing affected setting %+v", v)
			}
		}
	}
	if !slices.Contains(got, clusterKey) || !slices.Contains(got, "pg19_objects") ||
		slices.Contains(got, "U6") {
		t.Errorf("expected sibling and cast evidence, no local U6: %v", got)
	}
}

func TestPG19DailyScopeGap(t *testing.T) {
	t.Parallel()
	c := &ClusterSettings{Rows: []SettingCount{}}
	c.summarize()
	r := Report{SourceMajor: 18, Target: Target{Major: 19, Method: PGUpgrade},
		ClusterSettings: c}
	f := Findings(r)
	if len(f) != 1 || f[0].Severity != "info" || f[0].Detail["check"] != clusterKey ||
		f[0].Detail["incomplete"] != true || !strings.Contains(f[0].Recommendation, "manually") {
		t.Errorf("incomplete read disappeared: %v", f)
	}
	r.ClusterSettings = nil
	if got := Findings(r); len(got) != 0 {
		t.Errorf("fabricated a check for an older report: %v", got)
	}
}
