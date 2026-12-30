package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const testClusterSubject = "all roles and databases"
const testClusterReminder = "Cluster-wide defaults can disappear during pg_upgrade. " +
	"Compare them on the copy before cutover."

func testClusterRow(name, value, subject string) Row {
	return Row{"name": name, "source": "global", "object": subject, "setting": value}
}

// A value inherited by a fresh connection is the same evidence, not a second action.
// The hosted PG18 trial covers the catalog SQL and reset on a retained backend.
func TestPG19LockGapCluster(t *testing.T) {
	for _, n := range []int{0, 1, 48, 49, 50, 61} {
		for _, locked := range []bool{false, true} {
			t.Run(fmt.Sprintf("stored=%d/lock=%t", n, locked), func(t *testing.T) {
				t.Parallel()
				input := lockGap19Input{routines: n}
				input.roles = []Row{testClusterRow("work_mem", "", testClusterSubject),
					testClusterRow(db19Warning, "on", testClusterSubject)}
				input.active = []Row{testClusterRow(db19Warning, "on", "server")}
				if locked {
					input.active = append(input.active, observedLockRow("command line", "96"))
				}
				b := lockGap19Brief(t, input.report(), n+1+len(input.active), locked)
				lockGap19Blockers(t, b, n)
				if b.Settings.Incomplete || !strings.Contains(b.Settings.Reason, "Cluster-wide") {
					t.Fatalf("unexpected cluster advice: %+v", b.Settings)
				}
				for _, r := range input.roles {
					want := db19Issue{r["name"], r["setting"], "global", testClusterSubject}
					lockGap19Evidence(t, b, want)
				}
				for _, plan := range []Brief{b, lockGap19Reopen(t, b)} {
					checkClusterReminder(t, plan, locked)
				}
			})
		}
	}
}

func checkClusterReminder(t *testing.T, b Brief, lock bool) {
	t.Helper()
	if len(b.Checklist) != 7 || b.Checklist[4].Step != "rehearsal" {
		t.Fatalf("lost the rehearsal at step five: %+v", b.Checklist)
	}
	for _, step := range b.Checklist {
		if step.Step != "rehearsal" {
			if strings.Contains(step.Detail, testClusterReminder) {
				t.Errorf("misplaced copy advice: %s", step.Step)
			}
			continue
		}
		if strings.Count(step.Detail, testClusterReminder) != 1 ||
			!strings.HasSuffix(step.Detail, testClusterReminder) ||
			!strings.Contains(step.Detail, "pg_column_compression") ||
			strings.Contains(step.Detail, briefLockName) != lock || step.Owner != "operator" {
			t.Errorf("lost the cluster, lock or compression check: %q", step.Detail)
		}
	}
}

func TestPG19LockGapClusterPartial(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(fmt.Sprintf("unread=%t", unread), func(t *testing.T) {
			t.Parallel()
			input := lockGap19Input{defaultsMissing: unread, routines: 1,
				active: []Row{testClusterRow(db19Warning, "on", "server")}}
			want := 1
			if unread {
				want++
			}
			b := lockGap19Brief(t, input.report(), want, false)
			lockGap19Blockers(t, b, 1)
			if !b.Settings.Incomplete || !slices.Contains(b.Blockers.Unknown, "U6") ||
				!strings.Contains(b.Settings.Reason, "fresh") ||
				(b.Settings.SQLState == "57014") != unread {
				t.Errorf("lost an unresolved global setting: %+v", b.Settings)
			}
			if unread {
				lockGap19Evidence(t, b, db19Issue{db19Warning, "on", "global", "current connection"})
			}
			if strings.Contains(stepIndex(t, b, "rehearsal").Detail, testClusterReminder) {
				t.Errorf("the stored cluster default was never established: %+v", b.Settings)
			}
		})
	}
}

func TestPG19LockGapClusterEmpty(t *testing.T) {
	t.Parallel()
	input := lockGap19Input{active: []Row{testClusterRow(db19Warning, "on", "server")}}
	b := newBrief(input.report(), briefFacts{}, BriefOptions{})
	if b.Settings == nil || b.Settings.Status != Unknown || b.Settings.Total != 0 ||
		len(b.Settings.Rows) != 0 || len(b.Blockers.Items) != 0 ||
		!slices.Contains(b.Blockers.Unknown, "U6") || !strings.Contains(b.Settings.Reason, "fresh") {
		t.Errorf("one retained value cannot establish a stored default: %+v", b.Settings)
	}
}
