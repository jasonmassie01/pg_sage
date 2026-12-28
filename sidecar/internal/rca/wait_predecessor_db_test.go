package rca

import "testing"

// Model output is unnecessary. The existing narration worker's committed
// UPDATE changes the tuple without changing the incident evidence. A second
// engine can have the same effect by persisting its just-hydrated state.
func TestWaitLifecycleUnrelatedWrite(t *testing.T) {
	for _, mode := range []string{"narration", "unchanged peer"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, id := newWaitStore(t)
			switch mode {
			case "narration":
				n := Narration{Text: "Shared buffer access", Source: NarrationDeterministic}
				owner.storeNarration(s.ctx, s.Pool, id, n)
				var text string
				err := s.QueryRow(s.ctx,
					"SELECT narration->>'text' FROM sage.incidents WHERE id=$1", id).Scan(&text)
				if err != nil || text != n.Text {
					t.Fatalf("missing concurrent narration: text=%q err=%v", text, err)
				}
			case "unchanged peer":
				s.save(t, s.restart(t))
			}
			s.hot(t, owner, id, waitWAL, 1)
			s.save(t, owner)
			s.require(t, id, waitWAL, 1, 1, 1)
		})
	}
}

// An operator's repair should unblock the next qualified wait and reuse
// the original incident. No restart, duplicate or false recurrence.
func TestWaitLifecycleRepair(t *testing.T) {
	s, _, id := newWaitStore(t)
	forceRevision := func(raw string) {
		t.Helper()
		_, err := s.Exec(s.ctx, `UPDATE sage.incidents SET causal_chain =
			jsonb_set(causal_chain,'{0,wait_revision}',$1::jsonb) WHERE id=$2`, raw, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	forceRevision(`"broken"`)
	peer := s.restart(t)
	forceRevision("12")
	got := s.hot(t, peer, "", waitWAL, 1)
	if got.ID != id {
		t.Fatalf("repaired incident replaced: %s -> %s", id, got.ID)
	}
	s.save(t, peer)
	s.require(t, id, waitWAL, 13, 1, 1)
}
