package approvalcard

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// Pure function. No mutable state or external dependencies.
func TestContentHashBindsApprovalTerms(t *testing.T) {
	q := queued(41, "alter_table", "ALTER TABLE public.t ALTER id SET STATISTICS 100",
		"ALTER TABLE public.t ALTER id SET STATISTICS -1", "moderate")
	hash := ContentHash(q)
	db := 2
	for _, change := range []func(*store.QueuedAction){
		func(a *store.QueuedAction) { a.DatabaseID = &db },
		func(a *store.QueuedAction) { a.PrincipalID = "agent_1" },
		func(a *store.QueuedAction) { a.IdentityKey = "revert_action:action:1" },
		func(a *store.QueuedAction) { a.Guardrails = []string{"one table"} },
		func(a *store.QueuedAction) { a.PreconditionHash = "snapshot" },
	} {
		altered := q
		change(&altered)
		if ContentHash(altered) == hash {
			t.Errorf("changed card still accepted %+v", altered)
		}
	}
}
