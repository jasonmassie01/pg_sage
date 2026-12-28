package ddlrules

func enforcementRules() []Rule {
	return []Rule{
		{
			ID: "ddl_constraint_disabled", LockLevel: "ACCESS EXCLUSIVE",
			Description: "This constraint will allow new rows that violate the rule.",
			SafeAltTemplate: "Keep enforcement on. To defer checking existing rows, use " +
				"NOT VALID where supported and validate after correcting the data.",
		},
		{
			ID: "ddl_constraint_enforce", LockLevel: "ACCESS EXCLUSIVE",
			Description: "Restoring enforcement can scan the table and fail on invalid values.",
			SafeAltTemplate: "Find and fix existing violations. Bound both the lock wait " +
				"and the statement time before enabling enforcement.",
		},
	}
}
