package collector

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Each case owns a snapshot from the normal settings read. Faults are local
// copies of the catalog row. No live setting is changed and no state is shared.
func ioCatalogSnapshot(t *testing.T) (*pgxpool.Pool, int, *ConfigSnapshot) {
	t.Helper()
	pool := testPool(t)
	var snap ConfigSnapshot
	if err := readConfigSettings(context.Background(), pool, &snap); err != nil {
		t.Fatalf("read settings for I/O evidence: %v", err)
	}
	return pool, serverVersion(t, pool), &snap
}

func TestPG19SettingsCatalogVersionEvidence(t *testing.T) {
	_, version, snap := ioCatalogSnapshot(t)
	row, ok := snap.ObservedSetting("server_version_num")
	if !ok || row.Setting != strconv.Itoa(version) || snap.SettingsMajor() != version/10000 {
		t.Fatalf("catalog version %d, row %+v, inferred major %d", version, row, snap.SettingsMajor())
	}
	for label, mutate := range map[string]func(*PGSetting){
		"wrong source":  func(s *PGSetting) { s.Source = "database" },
		"leading zero":  func(s *PGSetting) { s.Setting = "0" + s.Setting },
		"nondecimal":    func(s *PGSetting) { s.Setting = "18.7" },
		"wrong context": func(s *PGSetting) { s.Context = "user" },
		"wrong unit":    func(s *PGSetting) { s.Unit = "ms" },
		"pending":       func(s *PGSetting) { s.PendingRestart = true },
		"absent":        func(s *PGSetting) { s.Name = "work_mem" },
	} {
		broken := row
		mutate(&broken)
		sample := ConfigSnapshot{PGSettings: []PGSetting{broken}}
		if got := sample.SettingsMajor(); got != 0 {
			t.Errorf("%s certified major %d from %+v", label, got, broken)
		}
	}
	duplicate := ConfigSnapshot{PGSettings: []PGSetting{row, row}}
	if got := duplicate.SettingsMajor(); got != 0 {
		t.Errorf("duplicate version row certified major %d", got)
	}
}
