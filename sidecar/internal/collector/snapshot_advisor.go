package collector

import (
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/pgconf"
)

// ConfigSnapshot holds PostgreSQL configuration and runtime state
// collected for the advisor features.
type ConfigSnapshot struct {
	PGSettings          []PGSetting       `json:"pg_settings"`
	TableReloptions     []TableReloption  `json:"table_reloptions"`
	ConnectionStates    []ConnectionState `json:"connection_states"`
	WALPosition         string            `json:"wal_position"`
	ExtensionsAvailable []string          `json:"extensions_available"`
	// OwnsDatabase: pg_sage's role has the database owner's privileges, so
	// ALTER DATABASE ... SET can run (advisors-07). Unread (legacy rows),
	// it is false: database-scope changes stay advisory.
	OwnsDatabase bool `json:"owns_database,omitempty"`
}

// PGSetting holds a single row from pg_settings.
type PGSetting struct {
	Name           string `json:"name"`
	Context        string `json:"context"`
	Setting        string `json:"setting"`
	Unit           string `json:"unit"`
	Source         string `json:"source"`
	PendingRestart bool   `json:"pending_restart"`
	SetPrivilege   bool   `json:"set_privilege,omitempty"`
}

// TableReloption holds per-table reloptions (autovacuum overrides).
type TableReloption struct {
	SchemaName string `json:"schemaname"`
	RelName    string `json:"relname"`
	Reloptions string `json:"reloptions"`
}

// ConnectionState holds connection count and duration by state.
type ConnectionState struct {
	State              string  `json:"state"`
	Count              int     `json:"count"`
	AvgDurationSeconds float64 `json:"avg_duration_seconds"`
}

// ObservedSetting returns a single live value. Duplicates or pending changes
// leave the evidence ambiguous, so no advice can rely on that setting.
func (c *ConfigSnapshot) ObservedSetting(name string) (PGSetting, bool) {
	var row PGSetting
	for _, s := range c.PGSettings {
		if s.Name != name {
			continue
		}
		if row.Name != "" || s.PendingRestart || s.Setting == "" ||
			strings.TrimSpace(s.Source) == "" || s.Context == "" {
			return PGSetting{}, false
		}
		row = s
	}
	return row, row.Name != ""
}

// SettingsMajor reads the major from this snapshot, never from a cached
// connection or a missing parameter. Legacy snapshots return zero.
func (c *ConfigSnapshot) SettingsMajor() int {
	version, ok := c.ObservedSetting("server_version_num")
	if !ok || version.Context != "internal" || version.Unit != "" {
		return 0
	}
	n, err := strconv.ParseUint(version.Setting, 10, 32)
	if err != nil {
		return 0
	}
	return int(n / 10000)
}

// AdvisoryLimit checks the named reloadable worker or logging limit against
// the documented unit, range and major. It grants no permission to change it.
func (c *ConfigSnapshot) AdvisoryLimit(name string, major int) (PGSetting, int, bool) {
	doc, known := pgconf.AdviceOnlyDocs[name]
	row, ok := c.ObservedSetting(name)
	if !known || !ok || row.Context != "sighup" || row.Unit != doc.BaseUnit ||
		len(doc.NotesFor(major)) == 0 {
		return PGSetting{}, 0, false
	}
	switch row.Source {
	case "default", "configuration file", "command line", "override", "environment variable":
	default:
		return PGSetting{}, 0, false
	}
	value, err := strconv.ParseInt(row.Setting, 10, 32)
	if err != nil || float64(value) < doc.SafeMin || float64(value) > doc.SafeMax {
		return PGSetting{}, 0, false
	}
	return row, int(value), true
}
