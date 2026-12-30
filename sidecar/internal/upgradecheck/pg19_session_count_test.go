package upgradecheck

import (
	"fmt"
	"slices"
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
