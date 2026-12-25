// Package checkup combines live work, check receipts and recovery evidence.
// A missing finding is never proof that its check ran.
package checkup

type Spec struct {
	ID         string   `json:"id"`
	Area       string   `json:"area"`
	Name       string   `json:"name"`
	Core       bool     `json:"core"`
	Conditions []string `json:"-"`
}

var areaOrder = []string{"backups", "space", "speed", "safety", "tables", "postgres"}
var labels = map[string]string{"backups": "Backups", "space": "Space", "speed": "Speed",
	"safety": "Safety", "tables": "Tables and indexes", "postgres": "Postgres itself"}

// Conditions are aliases used by producers and the issue catalog for a
// check. More recent receipts take precedence over older observations.
func Specs() []Spec {
	var out []Spec
	add := func(area, id, name string, core bool, aliases ...string) {
		out = append(out, Spec{id, area, name, core, append([]string{id}, aliases...)})
	}
	add("backups", "backup", "Backup and test restore", true, "backup_stale", "restore_not_tested")
	add("backups", "backup_settings", "Backup retention and deletion protection", false,
		"backup_retention_below_policy", "backup_shares_delete_path", "pitr_window_below_policy")
	add("space", "disk_growth", "Time before storage fills", true, "forecast_disk_growth", "managed_storage_runway")
	add("space", "sequence_runway", "Time before a sequence runs out", true, "sequence_exhaustion")
	add("space", "xid_runway", "Transaction IDs remaining", true, "xid_wraparound")
	add("space", "multixact_runway", "Multi-transaction IDs remaining", true)
	add("space", "inactive_slot", "Unused replication slots", false)
	add("space", "slow_replication_slot", "Replication slots falling behind", false)
	add("speed", "query_regression", "Queries getting slower", false)
	add("speed", "plan_regression", "Slower query plans", false, "plan_flip_after_analyze")
	add("speed", "stale_statistics", "Outdated table statistics", false)
	add("speed", "temp_spill", "Queries writing temporary files", false)
	add("speed", "checkpoint_pressure", "Checkpoint write pressure", false)
	add("speed", "login_timeouts", "Timeouts for database logins", false, "AP-08")
	add("speed", "query_needs_rewrite", "Queries that need rewriting", true, "query_rewrite")
	add("speed", "lock_pileup", "Sessions waiting on locks", true, "lock_chain")
	add("speed", "connections_full", "Available connections", true, "connection_leak", "connection_pressure")
	add("safety", "rls_exposure", "Row access policies", true, "AP-03")
	add("safety", "role_attributes", "Powerful roles", false, "AP-01")
	add("safety", "definer_functions", "Functions running as their owner", false, "AP-05")
	add("safety", "public_create", "Who can create objects", false, "AP-07")
	add("safety", "shared_logins", "Shared logins", false, "AP-13")
	add("safety", "public_grants", "Access granted to everyone", true, "AP-15")
	add("safety", "unmanaged_logins", "Unmanaged logins", false, "AP-16")
	add("safety", "unsafe_writes", "Writes surviving a crash", true)
	add("safety", "torn_pages", "Protection against partial writes", true)
	add("safety", "damaged_data", "Data checksum failures", false)
	add("safety", "updates_refused", "Refused updates", false)
	add("tables", "no_primary_key", "Tables without a primary key", false, "lint_no_primary_key")
	add("tables", "int_pk", "Primary keys with limited range", false, "lint_int_pk")
	add("tables", "fk_type_mismatch", "Foreign key types", false, "lint_fk_type_mismatch")
	add("tables", "unindexed_fk", "Foreign key indexes", false, "missing_fk_index", "unindexed_foreign_key")
	add("tables", "duplicate_index", "Duplicate indexes", false)
	add("tables", "redundant_index", "Overlapping indexes", false)
	add("tables", "timestamp_no_tz", "Timestamps without a time zone", false, "lint_timestamp_no_tz")
	add("tables", "serial_usage", "Serial columns", false, "lint_serial_usage")
	add("tables", "cleanup_switched_off", "Automatic cleanup", true)
	add("tables", "missing_statistics", "Tables with no statistics", false)
	add("postgres", "server_eol", "PostgreSQL support dates", true)
	add("postgres", "extension_drift", "Extension versions", false)
	add("postgres", "upgrade_readiness", "Upgrade readiness", false)
	add("postgres", "pending_restart", "Settings waiting for a restart", false)
	return out
}
