package schema

// v2.6.1: nothing indexed sage.sre_budget_reservations by investigation.
// Its unique index sre_budget_request keys
// COALESCE(investigation_id, <zero uuid>), an expression that cannot serve
// investigation_id = x. So the retention purge's held-budget anti-join
// (sre.keepHeldBudget) read the whole table on every purge, at every
// analyzed size measured on PG18 (0 to 200,000 rows), and so did the
// foreign key's check each time an investigation was purged.
//
// The partial index serves both: each compares investigation_id with a
// value, which implies investigation_id IS NOT NULL, and rows without an
// investigation are never probed by either. Same procedure as the
// integration perf indexes (catalog checked first, INVALID rebuilt, built
// under the bootstrap lock). Idempotent.
var budgetReservationIndexes = []ledgerIndex{
	{"idx_sre_budget_investigation", "sre_budget_reservations",
		"INDEX %I ON sage.sre_budget_reservations " +
			"(deployment_id, database_id, investigation_id) " +
			"WHERE investigation_id IS NOT NULL"},
}

// ddlBudgetReservationIndexes is the migration: the checked index loop.
func ddlBudgetReservationIndexes() string {
	return ledgerIndexBlock("", budgetReservationIndexes)
}
