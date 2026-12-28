package plan

import "testing"

// The server-side lock observation is in migration.TestReaderEightLocks.
// This check exercises the swap, which also moves ownership.
func TestReaderEightSequenceSwap(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"integer", "bigint"} {
		facts := pkFacts()
		facts.Column.SequenceType = from
		p := mustSwap(t, facts, intReq())
		move := stepByName(t, p, "move_sequence")
		if !move.InTransaction || move.LockLevel != "SHARE ROW EXCLUSIVE" ||
			(!p.Degraded && len(move.Rules) == 0) {
			t.Errorf("sequence write lock omitted from plan: %+v", move)
		}
	}
}
