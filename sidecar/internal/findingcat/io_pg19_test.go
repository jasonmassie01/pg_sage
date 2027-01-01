package findingcat

import (
	"strings"
	"testing"
)

// The static registry has no runtime state or failure path beyond a missing entry.
func TestPG19SettingsCatalogDescription(t *testing.T) {
	io, found := Lookup("io_settings")
	if !found || len(io.Actions) != 0 || len(io.Severities) != 1 || io.Severities[0] != "info" ||
		!strings.Contains(io.Summary, "19") || !strings.Contains(io.Summary, "worker") {
		t.Errorf("catalog must describe PG19 worker advice without any actions: %+v", io)
	}
}
