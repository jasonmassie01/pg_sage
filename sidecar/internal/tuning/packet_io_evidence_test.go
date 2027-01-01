package tuning

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Builders use local immutable inputs. The full packet is assembled without a
// model call. Collector tests exercise actual SQL and failed snapshot reads.
func packetWithIO(rows ...collector.PGSetting) string {
	rows = append(rows, collector.PGSetting{Name: "work_mem", Setting: "4096",
		Unit: "kB", Context: "user", Source: "default"})
	snap := &collector.Snapshot{ConfigData: &collector.ConfigSnapshot{PGSettings: rows}}
	a := New(Settings{}, Deps{}, nil)
	return a.packetFor(context.Background(), Case{}, snap, Workload{}, nil, nil).Text
}

func TestPG19SettingsPacketMethodEvidence(t *testing.T) {
	method := collector.PGSetting{Name: "io_method", Setting: "sync",
		Context: "postmaster", Source: "configuration file"}
	worker := method
	worker.Setting = "worker"
	for _, v := range []string{"180001", "190002"} {
		version := collector.PGSetting{Name: "server_version_num", Setting: v,
			Context: "internal", Source: "default"}
		for _, valid := range []string{"sync", "worker", "io_uring"} {
			row := method
			row.Setting = valid
			if got := packetWithIO(version, row); !strings.Contains(got, "io_method = "+valid+" ") {
				t.Fatalf("%s lost %q in %q", v, valid, got)
			}
		}
		for _, bad := range [][]collector.PGSetting{
			{method, worker}, {worker, method}, {method, method},
		} {
			checkMissingIO(t, "io_method", version, bad[0], bad[1])
		}
		for _, change := range []func(*collector.PGSetting){
			func(s *collector.PGSetting) { s.Setting = "unsupported" },
			func(s *collector.PGSetting) { s.Setting = "" },
			func(s *collector.PGSetting) { s.Source = "" },
			func(s *collector.PGSetting) { s.Source = "database" },
			func(s *collector.PGSetting) { s.Context = "sighup" },
			func(s *collector.PGSetting) { s.Unit = "ms" },
			func(s *collector.PGSetting) { s.PendingRestart = true },
		} {
			bad := method
			change(&bad)
			checkMissingIO(t, "io_method", version, bad)
		}
	}
}

func checkMissingIO(t *testing.T, name string, rows ...collector.PGSetting) {
	t.Helper()
	text := packetWithIO(rows...)
	if strings.Contains(text, name+" =") || !strings.Contains(text, "work_mem = 4096kB") {
		t.Errorf("expected only verified rows, excluding %s, in %q", name, text)
	}
}

func TestPG19SettingsPacketInvalidVersion(t *testing.T) {
	version := collector.PGSetting{Name: "server_version_num", Setting: "190002",
		Context: "internal", Source: "default"}
	method := collector.PGSetting{Name: "io_method", Setting: "sync",
		Context: "postmaster", Source: "configuration file"}
	legacy := collector.PGSetting{Name: "io_workers", Setting: "3",
		Context: "sighup", Source: "default"}
	text := packetWithIO(method, legacy)
	if !strings.Contains(text, "io_method = sync") || !strings.Contains(text, "io_workers = 3") {
		t.Errorf("lost legacy settings: %s", text)
	}
	checkMissingIO(t, "io_method", method, version, version)
	checkMissingIO(t, "io_method", method, packetSettings19("190002").ConfigData.PGSettings[2])
	for _, invalid := range []string{"bad", "", "170001", "200000"} {
		version.Setting = invalid
		checkMissingIO(t, "io_method", method, legacy, version)
		checkMissingIO(t, "io_workers", method, legacy, version)
	}
}

func TestPG19SettingsPacketConcurrencyEvidence(t *testing.T) {
	version := collector.PGSetting{Name: "server_version_num", Setting: "190002",
		Context: "internal", Source: "default"}
	for _, name := range []string{"effective_io_concurrency", "maintenance_io_concurrency"} {
		row := collector.PGSetting{Name: name, Setting: "16", Context: "user", Source: "default"}
		if got := packetWithIO(version, row); !strings.Contains(got, name+" = 16 ") {
			t.Errorf("missing valid %s in %s", name, got)
		}
		checkMissingIO(t, name, version, row, row)
		row.Setting = "bad"
		checkMissingIO(t, name, version, row)
		row.Setting, row.PendingRestart = "16", true
		checkMissingIO(t, name, version, row)
	}
}
