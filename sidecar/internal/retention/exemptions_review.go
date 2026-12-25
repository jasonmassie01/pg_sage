package retention

var investigationExemptions = map[string]string{
	"queue_requester":    "deleted with its action_queue row (ON DELETE CASCADE)",
	"review_proposal":    "approval binding deleted with its plan (ON DELETE CASCADE)",
	"review_stage_run":   "deleted with its investigation (ON DELETE CASCADE)",
	"review_collection":  "deleted with its origin review (ON DELETE CASCADE)",
	"review_observation": "deleted with its investigation (ON DELETE CASCADE)",
	"review_investigation": "deleted with its review run after 400 days, " +
		"deadline at most 90 days",
	"review_producer_receipt": "current rule state, a single row per database and category",
}
