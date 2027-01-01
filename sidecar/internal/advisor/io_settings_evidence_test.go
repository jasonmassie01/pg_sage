package advisor

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// One advisor serially reviews one read per cycle. Collector tests exercise
// pg_settings and failed reads. Here the source also supplies broken snapshots
// that a healthy PostgreSQL catalog cannot produce.
type ioEvidenceSource struct{ snap *collector.Snapshot }

func (s ioEvidenceSource) LatestSnapshot() *collector.Snapshot { return s.snap }

func ioEvidenceRows(major int) []collector.PGSetting {
	rows := []collector.PGSetting{
		ioSetting("effective_io_concurrency", "16", "default"),
		ioSetting("maintenance_io_concurrency", "16", "default"),
		{Name: "io_method", Setting: "worker", Source: "default", Context: "postmaster"},
		{Name: "server_version_num", Setting: strconv.Itoa(major*10000 + 1),
			Source: "default", Context: "internal"},
	}
	if major == 19 {
		rows = append(rows,
			collector.PGSetting{Name: "io_min_workers", Setting: "2", Context: "sighup",
				Source: "default"},
			collector.PGSetting{Name: "io_max_workers", Setting: "8", Context: "sighup",
				Source: "default"})
	}
	return rows
}

// An emitted finding OR an evaluated category permits category-wide resolution.
// Both signals must be absent if even one required row is unreadable.
func checkIOCycle(t *testing.T, a *Advisor, rows []collector.PGSetting, evaluated bool,
	want ...string) {
	t.Helper()
	a.snaps = ioEvidenceSource{&collector.Snapshot{ConfigData: ioSnap(rows...)}}
	findings, err := a.Analyze(context.Background())
	if err != nil {
		t.Fatalf("reading settings: %v", err)
	}
	var ids []string
	for _, f := range ioFindings(findings) {
		if f.RecommendedSQL != "" || f.RollbackSQL != "" {
			t.Errorf("unexpected executable I/O advice: %+v", f)
		}
		ids = append(ids, f.ObjectIdentifier)
	}
	got := slices.Contains(a.LastEvaluatedCategories(), "io_settings")
	if !slices.Equal(ids, want) || got != evaluated {
		t.Errorf("findings %v evaluated=%t, want %v evaluated=%t", ids, got, want, evaluated)
	}
}

func TestPG19SettingsConcurrencyRecovery(t *testing.T) {
	for _, major := range []int{18, 19} {
		for i, low := range []string{"1", "10"} {
			rows := ioEvidenceRows(major)
			t.Run(strconv.Itoa(major)+"/"+rows[i].Name, func(t *testing.T) {
				a := newTestAdvisor(true, false, 0)
				a.WithPGVersion(major * 10000)
				rows[i].Setting, rows[i].Source = low, "configuration file"
				checkIOCycle(t, a, rows, true, "instance:"+rows[i].Name)
				checkIOCycle(t, a, slices.Delete(slices.Clone(rows), i, i+1), false)
				for _, bad := range []string{"", "bad", "-1", "1001", "2147483648"} {
					rows[i].Setting = bad
					checkIOCycle(t, a, rows, false)
				}
				rows[i].Setting = "1000"
				checkIOCycle(t, a, rows, true)
				rows[i].Setting, rows[i].Source = "0", "database user"
				a.WithInstanceOwner(func() (string, bool) { return "other", false })
				checkIOCycle(t, a, rows, true, "database:"+rows[i].Name)
				rows[i].PendingRestart = true
				checkIOCycle(t, a, rows, false)
			})
		}
	}
}

func TestPG19SettingsAmbiguousConcurrency(t *testing.T) {
	a := newTestAdvisor(true, false, 0)
	a.WithPGVersion(190001)
	for i := 0; i < 2; i++ {
		rows := ioEvidenceRows(19)
		rows[4].Setting = "9" // A real worker conflict cannot clear a stale concurrency row.
		rows[i].Setting, rows[i].Source = "1", "configuration file"
		checkIOCycle(t, a, append(rows, rows[i]), false)
		for _, change := range []func(*collector.PGSetting){
			func(s *collector.PGSetting) { s.Context = "sighup" },
			func(s *collector.PGSetting) { s.Source = "" },
			func(s *collector.PGSetting) { s.Source = "unknown" },
			func(s *collector.PGSetting) { s.Unit = "ms" },
		} {
			bad := slices.Clone(rows)
			change(&bad[i])
			checkIOCycle(t, a, bad, false)
		}
	}
}

func TestPG19SettingsInvalidVersionIsNotLegacy(t *testing.T) {
	a := newTestAdvisor(true, false, 0)
	a.WithPGVersion(180002)
	rows := ioEvidenceRows(18)
	rows[2].Setting, rows[2].Source = "sync", "configuration file"
	legacy := rows[:3:3]
	checkIOCycle(t, a, legacy, true, "instance:io_method")
	checkIOCycle(t, a, rows, true, "instance:io_method")
	checkIOCycle(t, a, append(rows, rows[3]), false)
	checkIOCycle(t, a, append(rows, ioEvidenceRows(19)[3]), false)
	checkIOCycle(t, a, append(legacy, ioEvidenceRows(19)[4]), false)
	for _, change := range []func(*collector.PGSetting){
		func(s *collector.PGSetting) { s.Setting = "bad" },
		func(s *collector.PGSetting) { s.Setting = "0" },
		func(s *collector.PGSetting) { s.Setting = "190001" },
		func(s *collector.PGSetting) { s.Context = "user" },
		func(s *collector.PGSetting) { s.Unit = "ms" },
		func(s *collector.PGSetting) { s.Source = "" },
		func(s *collector.PGSetting) { s.PendingRestart = true },
	} {
		bad := slices.Clone(rows)
		change(&bad[3])
		checkIOCycle(t, a, bad, false)
	}
	rows[2].PendingRestart = true
	checkIOCycle(t, a, append(rows, ioEvidenceRows(19)[3]), false)
	checkIOCycle(t, a, legacy, false)
	checkIOCycle(t, a, rows, false)
}

func TestPG19SettingsMethodEvidence(t *testing.T) {
	for _, major := range []int{18, 19} {
		a := newTestAdvisor(true, false, 0)
		a.WithPGVersion(major * 10000)
		rows := ioEvidenceRows(major)
		checkIOCycle(t, a, slices.Delete(slices.Clone(rows), 2, 3), false)
		rows[2].Setting, rows[2].Source = "sync", "configuration file"
		checkIOCycle(t, a, rows[:4], true, "instance:io_method")
		checkIOCycle(t, a, append(rows, rows[2]), false)
		rows[2].Setting = "io_uring"
		checkIOCycle(t, a, rows[:4], true)
		rows[2].Setting = "unsupported"
		checkIOCycle(t, a, rows, false)
		rows[2].Setting, rows[2].Context = "sync", "user"
		checkIOCycle(t, a, rows, false)
		rows[2].Context, rows[2].Source = "postmaster", "database"
		checkIOCycle(t, a, rows, false)
	}
}
