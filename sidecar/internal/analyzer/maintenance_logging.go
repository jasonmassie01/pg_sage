package analyzer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/collector"
)

// maintenanceLog describes one server-wide duration threshold. It is optional
// diagnostic context on an existing finding, never a reason to emit or act.
type maintenanceLog struct {
	name, lastRun string
	duration      int
	isDefault     bool
}

func maintenanceLogging(s *collector.Snapshot, analyze bool) maintenanceLog {
	if s.ConfigData == nil || !s.Available("config_data") {
		return maintenanceLog{}
	}
	major := s.ConfigData.SettingsMajor()
	name, lastRun := "log_autovacuum_min_duration", "last_autovacuum"
	if analyze {
		lastRun = "last_autoanalyze"
		if major == 19 {
			name = "log_autoanalyze_min_duration"
		}
	}
	row, ms, ok := s.ConfigData.AdvisoryLimit(name, major)
	if !ok {
		return maintenanceLog{}
	}
	return maintenanceLog{name, lastRun, ms, row.Source == "default"}
}

// PostgreSQL treats a table's -1 as inheritance, even if the server value
// disables logging. Heap options and TOAST options belong to different objects.
func (m maintenanceLog) guidance(t collector.TableStats) string {
	if m.name == "" || t.Relkind == "p" || t.Relpersistence == "t" {
		return ""
	}
	scope := "server"
	seen := false
	for _, option := range t.Reloptions {
		key, raw, found := strings.Cut(option, "=")
		if key != m.name {
			continue
		}
		ms, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32)
		if seen || !found || err != nil || ms < -1 {
			return ""
		}
		seen = true
		if ms >= 0 {
			m.duration, scope = int(ms), "table"
		}
	}
	if m.isDefault && scope == "server" {
		return ""
	}
	state := fmt.Sprintf("logs runs lasting at least %d ms", m.duration)
	switch m.duration {
	case -1:
		state = "is off"
	case 0:
		state = "logs all durations"
	}
	return fmt.Sprintf(" Check pg_stat_user_tables.%s for this table. "+
		"The %s setting %s %s.", m.lastRun, scope, m.name, state)
}
