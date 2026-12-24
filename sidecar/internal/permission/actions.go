package permission

// Action places one executor action type of 2.7.0 in the new model.
type Action struct {
	Purpose Purpose
	Kind    Kind
	Hazard  Hazard
}

// actions covers every entry of executor.contractRegistry. Read-only work is
// "tell": it changes nothing and needs no permission.
//
// What cannot be undone always asks, with three named exceptions: VACUUM,
// ANALYZE and, with the opt-in, ending a session that is idle in an open
// transaction. Cancelling a table change that waits or a statement that runs is
// not one of them.
//
// A person who presses "stop this agent" does not ask Decide: guard_freeze and
// guard_kill are then stop controls and work at every permission.
var actions = map[string]Action{
	"vacuum_table":  {Change, Upkeep, NoHazard},
	"analyze_table": {Change, Upkeep, NoHazard},

	"set_table_autovacuum":  {Change, TableSettings, NoHazard},
	"create_statistics":     {Change, TableSettings, NoHazard},
	"set_column_statistics": {Change, TableSettings, NoHazard},

	"create_index_concurrently": {Change, IndexAdd, NoHazard},
	"reindex_concurrently":      {Change, IndexAdd, NoUndo},
	"drop_unused_index":         {Change, IndexRemove, NoHazard},
	"replace_index":             {Change, IndexRemove, NoHazard},

	"alter_system_guc":          {Change, ServerSettings, NoHazard},
	"alter_database_guc":        {Change, ServerSettings, NoHazard},
	"promote_role_work_mem":     {Change, ServerSettings, NoHazard},
	"set_role_timeout":          {Change, ServerSettings, NoHazard},
	"set_role_connection_limit": {Change, ServerSettings, NoHazard},
	"apply_query_hint":          {Change, ServerSettings, NoHazard},
	"retire_query_hint":         {Change, ServerSettings, NoHazard},

	"cancel_backend":    {Change, StuckWork, NoUndo},
	"terminate_backend": {Change, StuckWork, NoHazard},

	"alter_table":      {Change, Schema, NoHazard},
	"retention_delete": {Change, Schema, DeletesData},

	"guard_role_ensure":         {Change, Security, NoHazard},
	"guard_role_retire":         {Change, Security, NoHazard},
	"guard_freeze":              {Change, Security, NoHazard},
	"guard_kill":                {Change, Security, NoHazard},
	"guard_unfreeze":            {Change, Security, NoHazard},
	"guard_grant":               {Change, Security, NoHazard},
	"guard_revoke":              {Change, Security, NoHazard},
	"revoke_public_grant":       {Change, Security, NoHazard},
	"enable_row_level_security": {Change, Security, NoHazard},

	"revert_created_index":      {Undo, IndexAdd, NoHazard},
	"revert_created_statistics": {Undo, TableSettings, NoHazard},
	"restore_dropped_index":     {Undo, IndexRemove, NoHazard},

	"diagnose_lock_blockers":              {Purpose: JustTell},
	"diagnose_runaway_query":              {Purpose: JustTell},
	"diagnose_connection_exhaustion":      {Purpose: JustTell},
	"diagnose_wal_replication":            {Purpose: JustTell},
	"diagnose_standby_conflicts":          {Purpose: JustTell},
	"diagnose_freeze_blockers":            {Purpose: JustTell},
	"diagnose_vacuum_pressure":            {Purpose: JustTell},
	"investigate_query_plan":              {Purpose: JustTell},
	"plan_bloat_remediation":              {Purpose: JustTell},
	"prepare_query_rewrite":               {Purpose: JustTell},
	"prepare_parameterized_query":         {Purpose: JustTell},
	"prepare_sequence_capacity_migration": {Purpose: JustTell},
	"ddl_preflight":                       {Purpose: JustTell},
}

// ForAction looks up an action type. An unknown one reports false; its Input
// then has no kind, so Decide asks.
func ForAction(actionType string) (Action, bool) {
	a, ok := actions[actionType]
	return a, ok
}

// Facts are what the type does not say but the checked SQL or the session
// does. A fact that nobody has shown stays false, and false asks.
type Facts struct {
	NotUnique       bool // the new index is not UNIQUE
	Concurrently    bool // it is built CONCURRENTLY; impossible on a partitioned table
	KeepsCleanup    bool // automatic cleanup of the table is not switched on by this
	IdleTransaction bool // the session to end is idle in an open transaction
}

// ForChange places an action type together with its facts. A UNIQUE index is
// Schema: from then on it can refuse a row that the app writes. Without
// CONCURRENTLY, writes wait for the build. Cleanup that is switched on stays
// on: pg_sage never turns it off.
func ForChange(actionType string, f Facts) (Action, bool) {
	a, ok := ForAction(actionType)
	switch actionType {
	case "create_index_concurrently":
		if !f.NotUnique {
			a.Kind = Schema
		}
		if !f.Concurrently {
			a.Hazard = BlocksWrites
		}
	case "set_table_autovacuum":
		if !f.KeepsCleanup {
			a.Hazard = NoUndo
		}
	case "terminate_backend":
		if !f.IdleTransaction {
			a.Hazard = NoUndo
		}
	}
	return a, ok
}
