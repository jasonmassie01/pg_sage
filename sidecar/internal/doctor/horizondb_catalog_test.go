package doctor

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/provider"
)

// Provider classification is a pure function of the collected facts.
func TestHorizonDBCatalogIdentity(t *testing.T) {
	for _, tc := range []struct {
		facts ProviderFacts
		want  Platform
	}{
		{ProviderFacts{Host: "db.internal", Roles: []string{"azure_pg_admin"}, HorizonDB: true},
			platformHorizonDB},
		{ProviderFacts{HorizonDB: true}, platformHorizonDB},
		{ProviderFacts{Host: "db.internal", Roles: []string{"azure_pg_admin"}}, platformAzure},
		{ProviderFacts{Host: "db.internal"}, unknownPlatform},
	} {
		if got := DetectProvider(tc.facts); got != tc.want {
			t.Errorf("%+v gave %+v, want %+v", tc.facts, got, tc.want)
		}
	}
}

func TestHorizonDBDoctorUsesRegisteredSettings(t *testing.T) {
	probes := provider.Probes()
	if !strings.Contains(probes[len(probes)-1].SQL, provider.HorizonDBSettingsSQL) {
		t.Fatal("last runtime probe omits the registered settings")
	}
	sql := strings.ToLower(strings.Join(strings.Fields(provider.HorizonDBSettingsSQL), " "))
	for _, marker := range []string{"from pg_catalog.pg_settings", "where name in (",
		"'horizondb_managed_disk.version'", "'horizondb_wait_stats.enabled'"} {
		if !strings.Contains(sql, marker) {
			t.Errorf("missing catalog predicate %q in %s", marker, sql)
		}
	}
	if strings.Contains(sql, "current_setting(") {
		t.Fatal("session overrides must not affect doctor identity")
	}
}
