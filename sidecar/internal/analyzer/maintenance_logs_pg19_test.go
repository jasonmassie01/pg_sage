package analyzer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Stateless rule calls read immutable snapshots. Collector tests cover actual SQL
// and read failures. Here we verify the findings an operator sees with those rows.
const (
	logAnalyze19 = "log_autoanalyze_min_duration"
	logVacuum19  = "log_autovacuum_min_duration"
)

func maintenanceSnapshot19(version, vacuum, analyze string) *collector.Snapshot {
	old := rules10Now.AddDate(0, 0, -20)
	table := staleTable("events", 4000, 50, &old)
	table.NDeadTup = 45000
	return &collector.Snapshot{Tables: []collector.TableStats{table},
		ConfigData: &collector.ConfigSnapshot{PGSettings: []collector.PGSetting{
			{Name: "server_version_num", Setting: version, Source: "default", Context: "internal"},
			{Name: logVacuum19, Setting: vacuum, Unit: "ms", Context: "sighup",
				Source: "configuration file"},
			{Name: logAnalyze19, Setting: analyze, Unit: "ms", Context: "sighup",
				Source: "configuration file"},
		}}}
}

func maintenancePair19(t *testing.T, snap *collector.Snapshot) (Finding, Finding) {
	t.Helper()
	vacuum := ruleTableBloat(snap, nil, rules10Config(), nil)
	analyze := ruleStaleStatisticsAt(snap, rules10Config(), rules10Now)
	if len(vacuum) != 1 || len(analyze) != 1 {
		t.Fatalf("expected bloat and stale statistics, got %+v, %+v", vacuum, analyze)
	}
	return vacuum[0], analyze[0]
}

func TestPG19SettingsLogGuidance(t *testing.T) {
	snap := maintenanceSnapshot19("190001", "250", "-1")
	v, a := maintenancePair19(t, snap)
	snap.ConfigData = nil
	oldV, oldA := maintenancePair19(t, snap)
	for _, tc := range []struct {
		got, original                  Finding
		setting, other, state, counter string
	}{
		{v, oldV, logVacuum19, logAnalyze19, "250 ms", "last_autovacuum"},
		{a, oldA, logAnalyze19, logVacuum19, "off", "last_autoanalyze"},
	} {
		text := tc.got.Recommendation
		for _, term := range []string{tc.setting, tc.state, tc.counter, "table"} {
			if !strings.Contains(text, term) || strings.Contains(text, tc.other) {
				t.Errorf("%s expected %q only for %s: %q", tc.got.Category, term, tc.setting, text)
			}
		}
		// These diagnostics can never alter the action, severity or execution evidence.
		tc.got.Recommendation = tc.original.Recommendation
		if !reflect.DeepEqual(tc.got, tc.original) {
			t.Errorf("%s advice altered finding beyond display text: %+v", tc.got.Category, tc.got)
		}
	}
}

func TestPG19SettingsLogBoundaries(t *testing.T) {
	for _, tc := range []struct{ version, vacuum, analyze, wantA, wantV string }{
		{"190002", "-1", "0", "all", "off"},
		{"190002", "0", "2147483647", "2147483647 ms", "all"},
		{"180002", "10", "32", "10 ms", "10 ms"},
		{"140010", "11", "32", "11 ms", "11 ms"},
		{"190002", "10", "-2", "", "10 ms"},
		{"190002", "10", "2147483648", "", "10 ms"},
		{"190002", "bad", "100", "100 ms", ""},
		{"190002", "", "100", "100 ms", ""},
		{"200002", "10", "11", "", ""},
		{"bad", "10", "11", "", ""},
	} {
		snap := maintenanceSnapshot19(tc.version, tc.vacuum, tc.analyze)
		v, a := maintenancePair19(t, snap)
		for text, term := range map[string]string{v.Recommendation: tc.wantV,
			a.Recommendation: tc.wantA} {
			if strings.Contains(text, "log_auto") != (term != "") || !strings.Contains(text, term) {
				t.Errorf("settings %+v: unexpected logging advice %q", tc, text)
			}
		}
		if tc.version != "190002" && strings.Contains(a.Recommendation, logAnalyze19) {
			t.Errorf("PG%s uses an unavailable parameter: %q", tc.version, a.Recommendation)
		}
	}
}

func TestPG19SettingsLogPartialRead(t *testing.T) {
	snap := maintenanceSnapshot19("190000", "80", "30")
	rows := snap.ConfigData.PGSettings
	snap.ConfigData.PGSettings = rows[:2]
	v, a := maintenancePair19(t, snap)
	if !strings.Contains(v.Recommendation, "80 ms") || strings.Contains(a.Recommendation, "log_") {
		t.Errorf("no fallback to vacuum logging on 19: %q, %q", v.Recommendation, a.Recommendation)
	}
	snap.ConfigData.PGSettings = rows
	rows[2].Unit = "s"
	_, a = maintenancePair19(t, snap)
	if strings.Contains(a.Recommendation, "log_") {
		t.Errorf("invalid unit: %q", a.Recommendation)
	}
	rows[2].Unit = "ms"
	snap.Unavailable = map[string]string{"config_data": "timeout"}
	v, a = maintenancePair19(t, snap)
	if strings.Contains(v.Recommendation+a.Recommendation, "log_") {
		t.Errorf("unavailable settings leaked into advice: %+v %+v", v, a)
	}
}

// A table's -1 inherits the server threshold. A server's -1 disables duration logging.
func TestPG19SettingsTableLogOverrides(t *testing.T) {
	snap := maintenanceSnapshot19("190000", "-1", "41")
	tab := &snap.Tables[0]
	tab.Reloptions = []string{logVacuum19 + "=15", logAnalyze19 + "=-1", "fillfactor=90"}
	v, a := maintenancePair19(t, snap)
	if !strings.Contains(v.Recommendation, "15 ms") || strings.Contains(v.Recommendation, "off") ||
		!strings.Contains(a.Recommendation, "41 ms") || strings.Contains(a.Recommendation, "off") {
		t.Errorf("PG19 table overrides/inheritance: %q, %q", v.Recommendation, a.Recommendation)
	}
	tab.Reloptions = []string{logAnalyze19 + "=nonsense", logVacuum19 + "=0"}
	v, a = maintenancePair19(t, snap)
	if strings.Contains(a.Recommendation, "log_") || !strings.Contains(v.Recommendation, "all") {
		t.Errorf("invalid table evidence: %q, %q", v.Recommendation, a.Recommendation)
	}
	snap.ConfigData.PGSettings[0].Setting = "180002"
	tab.Reloptions = []string{logVacuum19 + "=42"}
	v, a = maintenancePair19(t, snap)
	if !strings.Contains(v.Recommendation, "42 ms") || !strings.Contains(a.Recommendation, "42 ms") ||
		strings.Contains(a.Recommendation, logAnalyze19) {
		t.Errorf("PG18 shared table threshold: %q, %q", v.Recommendation, a.Recommendation)
	}
	tab.Reloptions = []string{logVacuum19 + "=42", logVacuum19 + "=0"}
	v, a = maintenancePair19(t, snap)
	if strings.Contains(v.Recommendation+a.Recommendation, "log_") {
		t.Errorf("duplicate thresholds: %q, %q", v.Recommendation, a.Recommendation)
	}
}
