package recommendation

import (
	"strings"
	"testing"
)

// Stateless. Database-backed revision and queue transitions are covered in
// analyzer.TestOrdinarySignalFindingRevisions.
func TestOrdinarySignalContentBindsOnlyReviewedIdentity(t *testing.T) {
	for _, fn := range []string{"pg_terminate_backend", "pg_cancel_backend"} {
		p := Proposal{DatabaseName: "db", Category: "runaway_query", Target: "pid:42",
			ForwardSQL: "SELECT " + fn + "(42)", Evidence: map[string]any{}}
		old := ContentHash(p)
		key := IdentityKey(p)
		p.Evidence["signal_generation"] = "v1:" + strings.Repeat("a", 64)
		first := ContentHash(p)
		p.Evidence["total_blocked"] = 4
		if first == old || ContentHash(p) != first || IdentityKey(p) != key {
			t.Fatalf("%s did not distinguish legacy identity from stable evidence", fn)
		}
		p.Evidence["signal_generation"] = "v1:" + strings.Repeat("b", 64)
		if ContentHash(p) == first || IdentityKey(p) != key {
			t.Fatal("target refresh kept approval")
		}
		p.ForwardSQL = "ANALYZE public.t"
		normal := ContentHash(p)
		delete(p.Evidence, "signal_generation")
		if normal != ContentHash(p) {
			t.Fatal("unrelated evidence changed normal approval")
		}
	}
}
