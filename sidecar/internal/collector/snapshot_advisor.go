package collector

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
