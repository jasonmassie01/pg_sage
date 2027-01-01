package collector

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Compare the actual collector and its consumers with a separate, single-row
// read. Tests only mutate local copies. No shared writes or concurrent state.
func catalogIORow(t *testing.T, pool *pgxpool.Pool, name string) PGSetting {
	t.Helper()
	var row PGSetting
	err := pool.QueryRow(context.Background(), `SELECT name, context, setting,
        COALESCE(unit,''), source, COALESCE(pending_restart,false)
        FROM pg_catalog.pg_settings WHERE name = $1`, name).Scan(
		&row.Name, &row.Context, &row.Setting, &row.Unit, &row.Source, &row.PendingRestart)
	if err != nil {
		t.Fatalf("compare live %s with settings snapshot: %v", name, err)
	}
	return row
}

func TestPG19SettingsCatalogIOEvidence(t *testing.T) {
	pool, version, snap := ioCatalogSnapshot(t)
	major := version / 10000
	if snap.LegacyIOSettings() {
		t.Fatal("live snapshot classified as legacy")
	}
	for _, name := range []string{"io_method", "effective_io_concurrency",
		"maintenance_io_concurrency"} {
		got, ok := snap.ObservedIO(name)
		if name == "io_method" && major < 18 {
			if ok || got != (PGSetting{}) {
				t.Errorf("PG%d unexpectedly reported a method: %+v", major, got)
			}
			continue
		}
		want := catalogIORow(t, pool, name)
		if !ok || got != want {
			t.Errorf("PG%d observed %s = %+v (%t), catalog %+v", major, name, got, ok, want)
		}
	}
	for name, present := range map[string]bool{
		"io_workers":                   major == 18,
		"io_min_workers":               major == 19,
		"io_max_workers":               major == 19,
		"log_autovacuum_min_duration":  major >= 14 && major <= 19,
		"log_autoanalyze_min_duration": major == 19,
	} {
		got, value, ok := snap.AdvisoryLimit(name, major)
		if !present {
			if ok || got != (PGSetting{}) || value != 0 {
				t.Errorf("PG%d unexpected %s = %+v (%d)", major, name, got, value)
			}
			continue
		}
		want := catalogIORow(t, pool, name)
		if !ok || got != want || strconv.Itoa(value) != want.Setting {
			t.Errorf("PG%d %s = %+v, %d (%t), catalog %+v", major, name, got, value, ok, want)
		}
	}
}

func TestPG19SettingsLegacyEvidence(t *testing.T) {
	old := PGSetting{Name: "io_workers", Setting: "3", Context: "sighup", Source: "default"}
	snap := ConfigSnapshot{PGSettings: []PGSetting{old}}
	if !snap.LegacyIOSettings() || snap.SettingsMajor() != 0 {
		t.Fatal("legacy snapshot with no version row lost its old worker evidence")
	}
	for _, name := range []string{"server_version_num", "io_min_workers", "io_max_workers",
		"log_autoanalyze_min_duration"} {
		snap.PGSettings = []PGSetting{old, {Name: name}}
		if snap.LegacyIOSettings() || snap.SettingsMajor() != 0 {
			t.Errorf("unreadable %s permitted a legacy fallback or supplied a major", name)
		}
	}
}

func rejectObservedIO(t *testing.T, name string, rows ...PGSetting) {
	t.Helper()
	snap := ConfigSnapshot{PGSettings: rows}
	if got, ok := snap.ObservedIO(name); ok || got != (PGSetting{}) {
		t.Errorf("trusted %s = %+v from %+v", name, got, rows)
	}
}

func TestPG19SettingsObservedIOFaults(t *testing.T) {
	for _, row := range []PGSetting{
		{Name: "io_method", Setting: "worker", Context: "postmaster", Source: "command line"},
		{Name: "effective_io_concurrency", Setting: "0", Context: "user", Source: "database"},
		{Name: "maintenance_io_concurrency", Setting: "1000", Context: "user", Source: "session"},
	} {
		snap := ConfigSnapshot{PGSettings: []PGSetting{row}}
		if got, ok := snap.ObservedIO(row.Name); !ok || got != row {
			t.Errorf("lost valid boundary %+v, got %+v", row, got)
		}
		rejectObservedIO(t, row.Name)
		rejectObservedIO(t, row.Name, row, row)
		for _, change := range []func(*PGSetting){
			func(s *PGSetting) { s.Unit = "ms" },
			func(s *PGSetting) { s.Source = "unknown" },
			func(s *PGSetting) { s.Source = " " },
			func(s *PGSetting) { s.Context = "sighup" },
			func(s *PGSetting) { s.Setting = "" },
			func(s *PGSetting) { s.Setting = "invalid" },
			func(s *PGSetting) { s.Setting = "1001" },
			func(s *PGSetting) { s.PendingRestart = true },
		} {
			bad := row
			change(&bad)
			rejectObservedIO(t, row.Name, bad)
		}
	}
	rejectObservedIO(t, "work_mem", PGSetting{
		Name: "work_mem", Setting: "4", Context: "user", Source: "default",
	})
}

func TestPG19SettingsAdvisoryLimitFaults(t *testing.T) {
	row := PGSetting{Name: "io_max_workers", Setting: "8", Context: "sighup", Source: "default"}
	for _, change := range []func(*PGSetting){
		func(s *PGSetting) { s.Unit = "ms" },
		func(s *PGSetting) { s.Source = "database user" },
		func(s *PGSetting) { s.Setting = "abc" },
		func(s *PGSetting) { s.Setting = "33" },
		func(s *PGSetting) { s.Setting = "0" },
		func(s *PGSetting) { s.PendingRestart = true },
	} {
		bad := row
		change(&bad)
		snap := ConfigSnapshot{PGSettings: []PGSetting{bad}}
		got, n, ok := snap.AdvisoryLimit(row.Name, 19)
		if ok || got != (PGSetting{}) || n != 0 {
			t.Errorf("invalid limit %+v supplied %+v and %d", bad, got, n)
		}
	}
}
