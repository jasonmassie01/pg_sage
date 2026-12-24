package firstlook

import (
	"strings"
	"testing"
)

// No external service or shared state. Verify that advice stays on this
// platform for both empty and populated observations.
func TestHorizonDBDiagnostics(t *testing.T) {
	for _, e := range []Extensions{{}, allReady()} {
		caps, _ := ExtensionCapabilities(e, "horizondb")
		logs := LogRCACapability(LogSettings{Known: true, Destination: "csvlog",
			LoggingCollector: "on"}, "horizondb")
		if logs.Status != CapabilityUnavailable || len(caps) != 3 {
			t.Fatalf("unexpected diagnostics: %s, %d capabilities", logs.Status, len(caps))
		}
		if e.StatStatementsInstalled && capability(caps, CapStatStatements).Status != CapabilityOK {
			t.Fatal("working statement statistics lost")
		}
		for _, c := range append(caps, logs) {
			steps := strings.Join(c.Steps, " ")
			unsafe := []string{"ALTER SYSTEM", "flexible-server", "apt install", "pg_reload_conf"}
			for _, bad := range unsafe {
				if strings.Contains(steps, bad) {
					t.Errorf("%s recommends %q", c.Name, steps)
				}
			}
			if c.Status != CapabilityOK && !strings.Contains(steps, "HorizonDB") {
				t.Errorf("%s lacks HorizonDB guidance: %q", c.Name, steps)
			}
		}
	}
}

// The HorizonDB catalog can advertise extensions outside the pool allowlist.
// Cover the observed transitions between a new pool and an instrumented database.
func TestHorizonDBPoolInstrumentation(t *testing.T) {
	for _, loaded := range []*bool{nil, boolp(false), boolp(true)} {
		e := Extensions{StatStatementsLoaded: loaded, HypoPGAvailable: true}
		caps, _ := ExtensionCapabilities(e, "HorizonDB")
		c := capability(caps, CapStatStatements)
		steps := strings.Join(c.Steps, " ")
		needsPreload := loaded == nil || !*loaded
		if strings.Contains(steps, "shared_preload_libraries") != needsPreload ||
			strings.Contains(steps, "restart") != needsPreload {
			t.Errorf("unexpected preload guidance, need preload=%t, got %q", needsPreload, steps)
		}
		for _, want := range []string{"parameter group", "azure.extensions",
			"pg_stat_statements.track", createStatements} {
			if !strings.Contains(steps, want) {
				t.Errorf("missing %q in %q", want, steps)
			}
		}
		hypo := capability(caps, CapHypoPG)
		if hypo.Status == CapabilityOK ||
			!strings.Contains(strings.Join(hypo.Steps, " "), "support") {
			t.Errorf("catalog presence does not guarantee allowlist support: %+v", hypo)
		}
	}
}
