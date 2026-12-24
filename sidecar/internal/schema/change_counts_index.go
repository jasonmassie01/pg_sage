package schema

// Keep the narrow facts for the daily digest and all-time counts in time
// and action order. No statement text, predicted evidence or free-form reason is indexed.
var changeCountsIndexes = []ledgerIndex{
	{"idx_action_log_change_counts", "action_log",
		"INDEX %I ON sage.action_log " +
			"(executed_at, id) INCLUDE (outcome, approved_by, measured_at) " +
			"WHERE outcome <> 'failed'"},
	{"idx_action_outcome_change_counts", "action_outcome",
		"INDEX %I ON sage.action_outcome " +
			"(action_log_id) INCLUDE (verdict, decided_at) " +
			"WHERE verdict <> 'pending'"},
	{"idx_action_log_finding_page", "action_log",
		"INDEX %I ON sage.action_log " +
			"(finding_id, executed_at DESC, id DESC) WHERE finding_id IS NOT NULL"},
}
