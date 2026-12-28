package tuning

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Each builder is local. Real catalog shape and query errors are checked in collector.
func packetSettings19(version string) *collector.Snapshot {
	return &collector.Snapshot{ConfigData: &collector.ConfigSnapshot{
		PGSettings: []collector.PGSetting{
			{Name: "server_version_num", Setting: version, Source: "default", Context: "internal"},
			{Name: "io_workers", Setting: "3", Source: "default", Context: "sighup"},
			{Name: "io_min_workers", Setting: "2", Source: "default", Context: "sighup"},
			{Name: "io_max_workers", Setting: "8", Source: "default", Context: "sighup"},
			{Name: "log_autoanalyze_min_duration", Setting: "-1", Unit: "ms",
				Source: "configuration file", Context: "sighup"},
			{Name: "log_autovacuum_min_duration", Setting: "20", Unit: "ms",
				Source: "configuration file", Context: "sighup"},
			{Name: "log_directory", Setting: "private", Context: "sighup"},
		}}}
}

func TestPG19SettingsPacket(t *testing.T) {
	for _, version := range []string{"140000", "170001", "180005", "190002", "bad", "200000"} {
		snap := packetSettings19(version)
		p := &packetBuilder{limit: maxPacketBytes}
		writeSettings(p, snap)
		text := p.text()
		pg19 := version == "190002"
		known := version != "bad" && version != "200000"
		for term, want := range map[string]bool{
			"io_workers = 3": version == "180005",
			"io_min_workers = 2 (source default, context sighup)":                             pg19,
			"io_max_workers = 8 (source default, context sighup)":                             pg19,
			"log_autoanalyze_min_duration = -1ms (source configuration file, context sighup)": pg19,
			"log_autovacuum_min_duration = 20ms":                                              known,
			"log_directory":                                                                   false,
		} {
			if strings.Contains(text, term) != want {
				t.Errorf("%s expected %q present=%v in %q", version, term, want, text)
			}
		}
	}
}

func TestPG19SettingsPacketUnreadable(t *testing.T) {
	snap := packetSettings19("190000")
	snap.Unavailable = map[string]string{"config_data": "timeout"}
	p := &packetBuilder{limit: maxPacketBytes}
	writeSettings(p, snap)
	if got := p.text(); got != "" {
		t.Errorf("stale settings appeared after failed read: %q", got)
	}
	snap.Unavailable = nil
	p = &packetBuilder{limit: 86}
	writeSettings(p, snap)
	if !p.truncated || p.b.Len() > p.limit || !strings.Contains(p.text(), "truncated") {
		t.Errorf("settings overran or hid packet truncation: %q", p.b.String())
	}
}
