package config

import (
	"strings"
	"testing"
)

// No shared state. Fleet lifecycle tests exercise concurrent publication.
func TestReservedAliasConfig(t *testing.T) {
	for _, mode := range []string{"fleet", "standalone"} {
		for _, alias := range []string{"all", ".", ".."} {
			cfg := DefaultConfig()
			cfg.Mode = mode
			cfg.Databases = []DatabaseConfig{{Name: alias, Host: "db", Database: alias}}
			cfg.normalize()
			err := cfg.validateFleetDatabases()
			if err == nil || !strings.Contains(err.Error(), "reserved") ||
				!strings.Contains(err.Error(), "databases[0]") {
				t.Errorf("%s accepted ambiguous alias %q: %v", mode, alias, err)
			}
			cfg.Databases[0].Name = "All.Orders_1-x"
			if err := cfg.validateFleetDatabases(); err != nil || cfg.Databases[0].Database != alias {
				t.Errorf("%s rejected physical name %q: %v", mode, alias, err)
			}
		}
	}
	for _, name := range []string{"ALL", "all.", ".all", "...", "db..x", strings.Repeat("b", 63)} {
		if err := ValidateDatabaseName(name); err != nil {
			t.Errorf("legal alias %q: %v", name, err)
		}
	}
}

func TestReservedAliasStandaloneIdentities(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range []string{"all", ".", "..", "x/y", "x y", "café", "x_y", "orders"} {
		cfg := DefaultConfig()
		cfg.Postgres.Database = name
		d := cfg.standaloneDatabase()
		if err := ValidateDatabaseName(d.Name); err != nil || seen[d.Name] || d.Database != name ||
			cfg.standaloneDatabase().Name != d.Name {
			t.Errorf("alias %q invalid, reused or unstable for %q: %v", d.Name, name, err)
		}
		if ValidateDatabaseName(name) == nil && d.Name != name {
			t.Errorf("legal implicit name changed: %q to %q", name, d.Name)
		}
		seen[d.Name] = true
	}
	cfg := DefaultConfig()
	cfg.Postgres.DatabaseURL = "postgres://db.example.test/%2e%2e"
	d := cfg.standaloneDatabase()
	if d.Database != ".." || ValidateDatabaseName(d.Name) != nil || !seen[d.Name] {
		t.Errorf("URL and field disagree: physical=%q alias=%q", d.Database, d.Name)
	}
}

func TestReservedAliasDiscoverySource(t *testing.T) {
	s := DiscoverySourceConfig{Name: "all", Type: "cluster", Member: "All", Owner: "test"}
	if err := s.validate(); err != nil {
		t.Fatalf("source prefix or case-sensitive alias was rejected: %v", err)
	}
	for _, name := range []string{"all", ".", ".."} {
		s.Member = name
		if err := s.validate(); err == nil || !strings.Contains(err.Error(), "member") {
			t.Errorf("accepted ambiguous credential member %q: %v", name, err)
		}
		branch := DiscoverySourceConfig{Name: "all", Type: "neon", Owner: "test", Database: name}
		if err := branch.validate(); err != nil {
			t.Errorf("rejected physical database %q: %v", name, err)
		}
	}
}
