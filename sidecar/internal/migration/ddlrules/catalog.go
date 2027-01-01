// Package ddlrules is the DDL safety rule catalog: each rule's lock level,
// whether it rewrites the table, and its safer alternative. It is the one
// lock table: the migration classifier matches statements to these rules
// and the case preflight reads their lock level and rewrite from here
// (migration-01). It imports nothing so any package can use it.
package ddlrules

// Rule describes a single DDL safety rule. The classifier's patterns are
// keyed by ID.
type Rule struct {
	ID              string
	LockLevel       string
	RequiresRewrite bool
	Description     string
	SafeAltTemplate string // prose or SQL; never a format string
}

// Catalog returns the rule definitions, in classification order.
func Catalog() []Rule {
	rules := schemaRules()
	rules = append(rules, columnRules()...)
	rules = append(rules, alterLockRules()...)
	rules = append(rules, maintenanceRules()...)
	rules = append(rules, formRules()...)
	rules = append(rules, swapFormRules()...)
	rules = append(rules, enforcementRules()...)
	rules = append(rules, repackRules()...)
	rules = append(rules, dataRules()...)
	return rules
}

// A change with no table rewrite can still stop traffic in the lock queue.
func alterLockRules() []Rule {
	return []Rule{
		{
			ID: "ddl_replace_view", LockLevel: "ACCESS EXCLUSIVE",
			Description: "Replacing an existing view can stop reads and writes through it.",
			SafeAltTemplate: "Check for long transactions using the view. Bound the lock " +
				"wait and commit promptly.",
		},
		{
			ID: "ddl_alter_sequence", LockLevel: "SHARE ROW EXCLUSIVE",
			Description: "Changing a sequence can block inserts that need the next value.",
			SafeAltTemplate: "Limit the wait. Keep the transaction short and retry when " +
				"inserts are quiet.",
		},
		{
			ID: "ddl_alter_table_lock", LockLevel: "ACCESS EXCLUSIVE",
			Description: "Even a short table change can queue reads and writes " +
				"while it waits for an exclusive lock.",
			SafeAltTemplate: "Check for long transactions. Bound the lock wait and total " +
				"statement time, then commit promptly or roll back and retry later.",
		},
		{
			ID: "ddl_alter_writer_lock", LockLevel: "SHARE ROW EXCLUSIVE",
			Description: "This table change can block writes until the transaction ends.",
			SafeAltTemplate: "Limit lock waits and keep the transaction short. " +
				"Retry when writes are quiet.",
		},
		{
			ID: "ddl_alter_maintenance_lock", LockLevel: "SHARE UPDATE EXCLUSIVE",
			Description:     "This change can wait behind vacuum or other maintenance.",
			SafeAltTemplate: "Avoid overlapping maintenance and bound the lock wait.",
		},
		{
			ID: "ddl_validate_constraint", LockLevel: "SHARE UPDATE EXCLUSIVE",
			Description: "Validation can fail if existing rows violate the constraint.",
			SafeAltTemplate: "Check existing rows and correct violations first. " +
				"Validate separately with bounded time and monitor load.",
		},
	}
}

// schemaRules covers index, constraint, and table-level DDL.
func schemaRules() []Rule {
	return []Rule{
		{
			ID: "ddl_index_not_concurrent", LockLevel: "SHARE",
			Description:     "CREATE INDEX without CONCURRENTLY blocks writes",
			SafeAltTemplate: "Use CREATE INDEX CONCURRENTLY with the same definition",
		},
		{
			ID: "ddl_constraint_not_valid", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "ADD CHECK without NOT VALID scans the whole table",
			SafeAltTemplate: "ADD ... NOT VALID, then VALIDATE CONSTRAINT",
		},
		{
			ID: "ddl_fk_not_valid", LockLevel: "SHARE ROW EXCLUSIVE",
			Description:     "ADD FK without NOT VALID scans the table",
			SafeAltTemplate: "ADD ... NOT VALID, then VALIDATE CONSTRAINT",
		},
		{
			ID: "ddl_drop_column", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "DROP COLUMN: verify no dependent views/functions",
			SafeAltTemplate: "Verify no dependent views/functions before dropping",
		},
		{
			ID: "ddl_drop_table", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "DROP TABLE: verify no foreign key references",
			SafeAltTemplate: "Verify no foreign key references before dropping",
		},
		{
			ID: "ddl_attach_partition_no_check", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "ATTACH PARTITION without prior CHECK scans the partition",
			SafeAltTemplate: "Add CHECK matching partition bound on child before ATTACH",
		},
		{
			ID: "ddl_primary_key_null_scan", LockLevel: "ACCESS EXCLUSIVE",
			Description: "Attaching a primary key can require a full table scan under an " +
				"exclusive lock unless every key column is already proven non-null.",
			SafeAltTemplate: "Verify NOT NULL on each key column. Validate missing checks " +
				"before attaching the index.",
		},
		{
			ID: "ddl_add_key_builds_index", LockLevel: "ACCESS EXCLUSIVE",
			Description: "ADD PRIMARY KEY/UNIQUE builds an index while holding " +
				"ACCESS EXCLUSIVE",
			SafeAltTemplate: "CREATE UNIQUE INDEX CONCURRENTLY, then " +
				"ADD CONSTRAINT ... USING INDEX",
		},
	}
}

// columnRules covers ALTER COLUMN and ADD COLUMN operations.
func columnRules() []Rule {
	return []Rule{
		{
			ID: "ddl_set_not_null", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "SET NOT NULL requires full table scan to verify",
			SafeAltTemplate: "Add CHECK (col IS NOT NULL) NOT VALID, VALIDATE, then SET NOT NULL",
		},
		{
			ID: "ddl_set_expression", LockLevel: "ACCESS EXCLUSIVE", RequiresRewrite: true,
			Description: "From PostgreSQL 17, changing a stored generation expression " +
				"rewrites existing rows. A virtual column has no stored values to rewrite.",
			SafeAltTemplate: "Check the generation kind and expression before scheduling the change.",
		},
		{
			ID: "ddl_alter_type_rewrite", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description:     "Changing column type rewrites the entire table",
			SafeAltTemplate: "New column + trigger + backfill + swap",
		},
		{
			ID: "ddl_add_column_volatile_default", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description: "ADD COLUMN with a volatile DEFAULT (or serial, IDENTITY, " +
				"GENERATED ... STORED) rewrites the whole table",
			SafeAltTemplate: "Add nullable, backfill in batches, then add constraint",
		},
		{
			ID: "ddl_add_column_not_null_no_default", LockLevel: "ACCESS EXCLUSIVE",
			Description: "ADD COLUMN ... NOT NULL without a DEFAULT fails on a table that " +
				"has rows: they would hold no value (only a type with its own default, " +
				"such as some domains, can fill them)",
			SafeAltTemplate: "Give the column a constant DEFAULT, or add it nullable, " +
				"fill it in batches, then SET NOT NULL",
		},
	}
}

// maintenanceRules covers REINDEX, VACUUM, REFRESH, CLUSTER, etc.
func maintenanceRules() []Rule {
	return []Rule{
		{
			ID: "ddl_reindex_not_concurrent", LockLevel: "ACCESS EXCLUSIVE",
			Description:     "REINDEX blocks all access; use CONCURRENTLY instead",
			SafeAltTemplate: "REINDEX CONCURRENTLY",
		},
		{
			ID: "ddl_vacuum_full", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description:     "VACUUM FULL rewrites the table and blocks all access",
			SafeAltTemplate: "Use regular VACUUM instead",
		},
		{
			ID: "ddl_refresh_not_concurrent", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description: "REFRESH MATERIALIZED VIEW without CONCURRENTLY blocks reads",
			SafeAltTemplate: "Use CONCURRENTLY only on a populated view with a valid " +
				"unique index on ordinary columns covering all rows.",
		},
		{
			ID: "ddl_cluster", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description:     "CLUSTER rewrites the table and blocks all access",
			SafeAltTemplate: "Schedule during maintenance window",
		},
		{
			ID: "ddl_set_tablespace", LockLevel: "ACCESS EXCLUSIVE",
			RequiresRewrite: true,
			Description:     "SET TABLESPACE moves data under ACCESS EXCLUSIVE lock",
			SafeAltTemplate: "Schedule during low-traffic window",
		},
		{
			ID: "ddl_missing_lock_timeout", LockLevel: "",
			Description: "No active lock wait limit was verified for this exclusive change.",
			SafeAltTemplate: "SET lock_timeout = '500ms' bounds each wait only. " +
				"Limit total time too and end the transaction promptly.",
		},
	}
}

// Lookup returns the catalog rule with id; ok is false for an id the
// catalog does not define.
func Lookup(id string) (Rule, bool) {
	for _, r := range Catalog() {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}
