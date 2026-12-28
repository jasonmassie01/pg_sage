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
// connection. Zero alone cannot distinguish an old snapshot from a bad read.
func (c *ConfigSnapshot) SettingsMajor() int {
	version, ok := c.ObservedSetting("server_version_num")
	if !ok || version.Context != "internal" || version.Unit != "" ||
		(version.Source != "default" && version.Source != "override") {
		return 0
	}
	n, err := strconv.ParseUint(version.Setting, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != version.Setting {
		return 0
	}
	return int(n / 10000)
}

// LegacyIOSettings reports whether this snapshot can predate version collection.
// Even an unreadable version row or a PG19-only setting rules out that fallback.
func (c *ConfigSnapshot) LegacyIOSettings() bool {
	for _, row := range c.PGSettings {
		switch row.Name {
		case "server_version_num", "io_min_workers", "io_max_workers",
			"log_autoanalyze_min_duration":
			return false
		}
	}
	return true
}

func serverSettingSource(source string) bool {
	switch source {
	case "default", "configuration file", "command line", "override", "environment variable":
		return true
	}
	return false
}

// ObservedIO validates one method or concurrency row for the advisor and tuning packet.
// The caller checks which settings exist on the snapshot's major.
func (c *ConfigSnapshot) ObservedIO(name string) (PGSetting, bool) {
	row, ok := c.ObservedSetting(name)
	if !ok || row.Unit != "" {
		return PGSetting{}, false
	}
	if name == "io_method" {
		switch row.Setting {
		case "worker", "sync", "io_uring":
			if row.Context == "postmaster" && serverSettingSource(row.Source) {
				return row, true
			}
		}
		return PGSetting{}, false
	}
	if row.Context != "user" {
		return PGSetting{}, false
	}
	switch row.Source {
	case "database", "database user", "user", "global", "client", "session":
	default:
		if !serverSettingSource(row.Source) {
			return PGSetting{}, false
		}
	}
	var doc pgconf.GUCDoc
	switch name {
	case "effective_io_concurrency":
		doc = pgconf.Docs[name]
	case "maintenance_io_concurrency":
		doc = pgconf.AdviceOnlyDocs[name]
	default:
		return PGSetting{}, false
	}
	n, err := strconv.ParseUint(row.Setting, 10, 32)
	if err != nil || float64(n) < doc.SafeMin || float64(n) > doc.SafeMax {
		return PGSetting{}, false
	}
	return row, true
}

// AdvisoryLimit checks the named reloadable worker or logging limit against
// the documented unit, range and major. It grants no permission to change it.
func (c *ConfigSnapshot) AdvisoryLimit(name string, major int) (PGSetting, int, bool) {
	doc, known := pgconf.AdviceOnlyDocs[name]
	row, ok := c.ObservedSetting(name)
	if !known || !ok || row.Context != "sighup" || row.Unit != doc.BaseUnit ||
		len(doc.NotesFor(major)) == 0 || !serverSettingSource(row.Source) {
		return PGSetting{}, 0, false
	}
	value, err := strconv.ParseInt(row.Setting, 10, 32)
	if err != nil || float64(value) < doc.SafeMin || float64(value) > doc.SafeMax {
		return PGSetting{}, 0, false
	}
	return row, int(value), true
}
