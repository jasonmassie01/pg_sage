package provider

import (
	"strings"
	"testing"
)

func TestHorizonDBDNSBoundaries(t *testing.T) {
	const zone = ".horizondb.azure.com"
	prefix := strings.Repeat(strings.Repeat("a", 63)+".", 3)
	maxName := prefix + strings.Repeat("a", 253-len(prefix)-len(zone)) + zone
	for host, want := range map[string]bool{
		maxName: true, "x" + maxName: false,
		"example" + zone: true, "example" + zone + ".": true,
		"RW.A1.EASTUS.PRIVATELINK.HORIZONDB.AZURE.COM": true,
		"ro." + zone: false, "privatelink" + zone: false,
		"\u212A" + zone:                  false, // Kelvin sign lowercases to ASCII k
		"db.postgres.database.azure.com": false, "": false,
	} {
		if got := IsHorizonDBHost(host); got != want {
			t.Errorf("IsHorizonDBHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// The immutable registry already has concurrent lookup and copy-isolation tests.
func TestHorizonDBGuidance(t *testing.T) {
	const name = " HorizonDB "
	if Canonical(name) != "horizondb" || !IsManaged(name) || Canonical("azure-horizon") != "" {
		t.Fatal("expected a distinct managed HorizonDB profile without inferred aliases")
	}
	text := strings.Join(PreloadSteps(name, "pg_stat_statements"), " ")
	if !strings.Contains(text, "HorizonDB") || !strings.Contains(text, "pg_stat_statements") {
		t.Fatalf("missing provider or extension in guidance %q", text)
	}
	for _, unsafe := range []string{"alter system", "flexible-server", "azure.extensions"} {
		if strings.Contains(strings.ToLower(text), unsafe) {
			t.Errorf("HorizonDB guidance includes %q in %q", unsafe, text)
		}
	}
}
