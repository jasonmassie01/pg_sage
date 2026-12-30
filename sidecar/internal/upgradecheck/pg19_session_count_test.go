package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Synthetic pairs isolate the action count from the presence of the lock warning.
// The hosted PG18 fixture covers actual SET, RESET and a retained backend.
func TestPG19LockGapSessionCounts(t *testing.T) {
	for _, source := range []string{"session", "client"} {
		for _, n := range []int{0, 1, MaxRows + 4} {
			for _, missing := range []bool{false, true} {
				label := fmt.Sprintf("%s/rows=%d/partial=%t", source, n, missing)
				t.Run(label, func(t *testing.T) {
					t.Parallel()
					for _, locked := range []bool{false, true} {
						checkSessionAction19(t, source, n, missing, locked)
					}
				})
			}
		}
	}
}

func checkSessionAction19(t *testing.T, source string, n int, missing, locked bool) {
	t.Helper()
	rows := []Row{{"name": db19Warning, "setting": "off", "source": source, "object": "server"}}
	if locked {
		rows = append(rows, observedLockRow("command line", "64"))
	}
	input := lockGap19Input{active: rows, routines: n, defaultsMissing: missing}
	brief := lockGap19Brief(t, input.report(), n+len(rows), locked)
	lockGap19Evidence(t, brief, db19Issue{db19Warning, "off", source, "server"})
	lockGap19Blockers(t, brief, n)
	if missing != brief.Settings.Incomplete ||
		slices.Contains(brief.Blockers.Unknown, "U6") != missing ||
		(brief.Settings.SQLState == "57014") != missing {
		t.Fatalf("lost defaults state with lock=%t: %+v", locked, brief.Settings)
	}
	saved := lockGap19Reopen(t, brief)
	if stepIndex(t, saved, "resolve_blockers") != stepIndex(t, brief, "resolve_blockers") {
		t.Fatalf("stored action count changed after opening, lock=%t", locked)
	}
}

func TestPG19LockGapAdviceScope(t *testing.T) {
	for _, source := range []string{"session", "client"} {
		for _, locks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/lock=%t", source, locks), func(t *testing.T) {
				t.Parallel()
				rows := []Row{{"name": stringMode, "setting": "off",
					"source": source, "object": "server"}}
				if locks {
					rows = append(rows, observedLockRow("command line", "64"))
				}
				r := lockGap19Input{active: rows, routines: 1, defaultsMissing: true}.report()
				b := lockGap19Brief(t, r, len(rows)+1, locks)
				lockGap19Blockers(t, b, 1)
				lockGap19Evidence(t, b, db19Issue{stringMode, "off", source, "server"})
				requireConnectionAdvice19(t, b, db19Warning, stringMode)
			})
		}
	}
}

func requireConnectionAdvice19(t *testing.T, b Brief, stored, observed string) {
	t.Helper()
	idx := slices.IndexFunc(b.Blockers.Items, func(item Blocker) bool { return item.Check == "U6" })
	if idx < 0 || b.Blockers.Items[idx].Total != 1 || b.Settings == nil {
		t.Fatalf("one stored item expected: %+v", b.Blockers)
	}
	advice := b.Blockers.Items[idx].Reason
	if advice != b.Settings.Reason || !strings.Contains(advice, "restore") ||
		!strings.Contains(advice, stored) || !strings.Contains(advice, observed) {
		t.Fatalf("keep the two distinct sources visible: %q", advice)
	}
	var removal, connection bool
	for _, sentence := range strings.Split(strings.ToLower(advice), ".") {
		reset := strings.Contains(sentence, "remove") || strings.Contains(sentence, "reset")
		if reset && strings.Contains(sentence, observed) {
			t.Errorf("session-only value included in removal instruction: %s", sentence)
		}
		removal = removal || (reset && strings.Contains(sentence, stored))
		connection = connection || (strings.Contains(sentence, "connection") &&
			strings.Contains(sentence, observed))
	}
	if !removal || !connection {
		t.Errorf("missing stored action or separate connection check: %q", advice)
	}
	for _, r := range b.Settings.Rows {
		if r["name"] == observed && !strings.Contains(strings.ToLower(r["change"]), "connection") {
			t.Errorf("missing connection-specific advice: %s", r["change"])
		}
	}
}
