package collector

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The collector runs one config query per snapshot, without shared mutable state.
func TestPG19SettingsSnapshot(t *testing.T) {
	for _, name := range []string{"server_version_num", "io_min_workers", "io_max_workers",
		"log_autovacuum_min_duration", "log_autoanalyze_min_duration"} {
		if strings.Count(configSettingsSQL, "'"+name+"'") != 1 {
			t.Errorf("expected one explicit selector for %s", name)
		}
	}
	for _, pattern := range []string{"'log_%", "'log%", "'io_%", "'io%"} {
		if strings.Contains(configSettingsSQL, pattern) {
			t.Errorf("settings read expanded to %s", pattern)
		}
	}

	// A failed stream must discard both the old settings and partially read values.
	q := newFakeConfigQuerier()
	interrupted := errors.New("settings stream interrupted")
	q.reads["pg_settings"] = fakeRead{rowsErr: interrupted, rows: [][]any{
		{"io_min_workers", "9", "", "configuration file", false, "sighup"},
	}}
	cs := ConfigSnapshot{PGSettings: []PGSetting{{Name: "io_workers"}}}
	err := readConfigSettings(context.Background(), q, &cs)
	if !errors.Is(err, interrupted) || cs.PGSettings != nil {
		t.Errorf("partial read retained settings %+v or lost stream error %v", cs, err)
	}
}

func TestPG19SettingsCatalog(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	version := serverVersion(t, pool)
	major := version / 10000
	var cs ConfigSnapshot
	if err := readConfigSettings(ctx, pool, &cs); err != nil {
		t.Fatal(err)
	}
	got := map[string]PGSetting{}
	for _, row := range cs.PGSettings {
		got[row.Name] = row
	}
	if got["server_version_num"].Setting != strconv.Itoa(version) {
		t.Errorf("settings major mismatch: %+v, expected %d", got["server_version_num"], version)
	}
	for _, name := range []string{"io_workers", "io_min_workers", "io_max_workers",
		"log_autovacuum_min_duration", "log_autoanalyze_min_duration"} {
		row, ok := got[name]
		exists := major >= 19
		if name == "io_workers" {
			exists = major == 18
		} else if name == "log_autovacuum_min_duration" {
			exists = true
		}
		if !ok || !exists {
			if ok != exists {
				t.Errorf("PG%d %s present = %v, want %v", major, name, ok, exists)
			}
			continue
		}
		var value string
		err := pool.QueryRow(ctx, "SELECT setting FROM pg_catalog.pg_settings WHERE name=$1",
			name).Scan(&value)
		isDuration := strings.HasPrefix(name, "log_")
		if err != nil || row.Setting != value || row.Source == "" || row.Context != "sighup" ||
			isDuration && row.Unit != "ms" || !isDuration && row.Unit != "" {
			t.Errorf("PG%d %s = %+v, live %q (%v)", major, name, row, value, err)
		}
	}
}
