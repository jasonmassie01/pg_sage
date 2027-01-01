package ddlrules

func repackRules() []Rule {
	return []Rule{
		{
			ID: "ddl_repack", LockLevel: "ACCESS EXCLUSIVE", RequiresRewrite: true,
			Description: "This rebuild can stop reads and writes for the entire copy.",
			SafeAltTemplate: "Check free space and WAL capacity. Rehearse a concurrent " +
				"rebuild if eligible or schedule downtime.",
		},
		{
			ID: "ddl_repack_concurrent", LockLevel: "ACCESS EXCLUSIVE", RequiresRewrite: true,
			Description: "The copy permits writes. The final swap can still block the application.",
			SafeAltTemplate: "Check the row identity, replication slots, old snapshots, " +
				"disk space and WAL first. Bound lock waits and run outside a transaction.",
		},
		{
			ID: "ddl_repack_database", LockLevel: "ACCESS EXCLUSIVE", RequiresRewrite: true,
			Description: "With no table named, this may rebuild multiple tables in this database.",
			SafeAltTemplate: "Select one eligible table. Rehearse it and confirm downtime " +
				"and free space before proceeding.",
		},
	}
}

// These describe operations a developer may embed in a migration. They
// confer no authority to copy rows, change privileges or perform writes.
func dataRules() []Rule {
	return []Rule{
		{
			ID: "dml_conflict_select", LockLevel: "ROW EXCLUSIVE",
			Description: "A missing row is inserted. On a conflict the existing row may be locked.",
			SafeAltTemplate: "Check the unique arbiter, SELECT rights and RETURNING result. " +
				"Test both insert and conflict paths with concurrent writers " +
				"before relying on row locks.",
		},
		{
			ID: "dml_conflict_nothing", LockLevel: "ROW EXCLUSIVE",
			Description:     "A conflicting row is skipped and will be absent from RETURNING.",
			SafeAltTemplate: "Check the expected insert count and handle the skipped rows.",
		},
		{
			ID: "copy_input", LockLevel: "ROW EXCLUSIVE",
			Description: "Loading rows can change data, skip input or replace bad values with nulls.",
			SafeAltTemplate: "Load a staging table first. Check header lines, rejected rows, " +
				"null counts and constraints against the input.",
		},
		{
			ID: "copy_output", LockLevel: "ACCESS SHARE",
			Description: "The export reads data and can hold a snapshot for the full transfer.",
			SafeAltTemplate: "Verify access, output columns and format. Limit the export " +
				"and check its destination before sharing data.",
		},
		{
			ID: "acl_change", LockLevel: "ACCESS SHARE",
			Description:     "This changes who can use the data, potentially through inherited rights.",
			SafeAltTemplate: "Review the effective grantees, columns, grantor and dependent grants.",
		},
	}
}
