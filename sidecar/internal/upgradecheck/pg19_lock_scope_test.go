package upgradecheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Independent inputs run in parallel. The database fixture supplies real timeouts.
// Negative cases cover missing and stale evidence, including a zero confirmed count.
// The public checks take catalog observations, so no external input parser is involved.
type lockGap19Input struct {
	roles, files, active []Row
	routines             int
	defaultsMissing      bool
}

const lockGap19Defaults = "Could not check role and database defaults."

func (f lockGap19Input) report() Report {
	r := lockBriefCase{}.report(18)
	for i := range r.Checks {
		c := &r.Checks[i]
		if c.ID != "U6" {
			continue
		}
		if f.defaultsMissing {
			c.gap(lockGap19Defaults, &pgconn.PgError{Code: "57014"})
		} else {
			checkInheritedSettings(f.active, f.roles, c)
		}
		routines := make([]Row, min(f.routines, MaxRows))
		for j := range routines {
			routines[j] = Row{"name": db19Warning, "setting": "on", "source": "routine",
				"object": fmt.Sprintf("public.gap_%03d()", j)}
		}
		active := effectiveRisks(f.active, f.files, !f.defaultsMissing, c)
		c.Total = len(f.roles) + f.routines + len(f.files) + len(active)
		notes := map[string]string{}
		for _, item := range removedSettings {
			notes[item.name] = item.note
		}
		if c.Total > 0 {
			settingVerdict(c, r.Target, notes, f.roles, routines, f.files, active)
		}
	}
	return r
}

func lockGap19Brief(t *testing.T, r Report, total int, lock bool) Brief {
	t.Helper()
	u := mustCheck(t, r, "U6")
	checkU6Finding(t, r, u)
	b := newBrief(r, briefFacts{}, BriefOptions{})
	if b.Settings == nil || u.Total != total || b.Settings.Total != total ||
		len(u.Rows) != min(total, MaxRows) || len(b.Settings.Rows) != len(u.Rows) ||
		b.Settings.Status != u.Status || b.Settings.Incomplete != u.Incomplete ||
		b.Settings.SQLState != u.SQLState {
		t.Fatalf("want %d observations in report and brief, got %+v, %+v", total, u, b.Settings)
	}
	if lock {
		checkLockWarning(t, u)
		requireLockRehearsal(t, b)
	} else {
		for _, step := range b.Checklist {
			rejectBriefLock(t, step.Title+" "+step.Detail)
		}
	}
	if first := stepIndex(t, b, "resolve_blockers"); first.Owner != "operator" {
		t.Errorf("wrong owner for U6 resolution: %+v", first)
	}
	return b
}

func lockGap19Evidence(t *testing.T, b Brief, want db19Issue) {
	t.Helper()
	seen := 0
	for _, row := range b.Settings.Rows {
		got := db19Issue{row["name"], row["setting"], row["source"], row["object"]}
		if got == want {
			seen++
			if _, ok := row["setting"]; !ok || strings.TrimSpace(row["change"]) == "" {
				t.Errorf("lost setting or advice on %+v", row)
			}
		}
	}
	if seen != 1 {
		t.Errorf("wanted one %+v, saw %d in %+v", want, seen, b.Settings.Rows)
	}
}

func lockGap19Blockers(t *testing.T, b Brief, confirmed int) {
	t.Helper()
	first := stepIndex(t, b, "resolve_blockers").Detail
	if confirmed == 0 {
		if b.Settings.Status != Warn || len(b.Blockers.Items) != 0 ||
			strings.Contains(b.Settings.Reason, "stop pg_upgrade during restore") ||
			strings.Contains(first, "before restore (") {
			t.Errorf("no confirmed restore risk, got %+v and %q", b.Blockers, first)
		}
		return
	}
	requireStoredBlocker(t, b, confirmed)
	item := b.Blockers.Items[0]
	action := fmt.Sprintf("U6 %s (%d)", item.Title, confirmed)
	if b.Settings.Status != Block || item.Reason != b.Settings.Reason ||
		strings.Count(first, action) != 1 {
		t.Errorf("expected %q once in %q, item %+v", action, first, item)
	}
}

func TestPG19LockGapInherited(t *testing.T) {
	for _, tc := range []struct {
		source, label string
		locked        bool
		routines      int
	}{
		{"database", "database", false, 0},
		{"database", "database", true, 0},
		{"user", "role", true, 0},
		{"database user", "role in database", true, 0},
		{"database", "database", true, 1},
		{"user", "role", true, MaxRows + 7},
	} {
		name := fmt.Sprintf("%s/lock=%t/routines=%d", tc.source, tc.locked, tc.routines)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			active := []Row{{"name": db19Warning, "setting": "on", "source": tc.source,
				"object": "server"}}
			if tc.locked {
				active = append(active, observedLockRow("command line", "64"))
			}
			f := lockGap19Input{active: active, routines: tc.routines, defaultsMissing: true}
			b := lockGap19Brief(t, f.report(), tc.routines+len(active), tc.locked)
			first := stepIndex(t, b, "resolve_blockers").Detail
			if !b.Settings.Incomplete || b.Settings.SQLState != "57014" ||
				!strings.Contains(b.Settings.Reason, lockGap19Defaults) ||
				b.Blockers.State != SectionUnknown ||
				!slices.Equal(b.Blockers.Unknown, []string{"U6"}) ||
				!strings.Contains(first, "U6") || strings.Contains(first, NoBlockersFound) ||
				!strings.Contains(strings.ToLower(b.Blockers.Summary), "incomplete") {
				t.Errorf("lost timed out defaults evidence: %+v, %q", b.Blockers, first)
			}
			lockGap19Evidence(t, b, db19Issue{db19Warning, "on", tc.label, "current connection"})
			if tc.locked {
				lockGap19Evidence(t, b, db19Issue{briefLockName, "64", "command line", "server"})
			}
			lockGap19Blockers(t, b, tc.routines)
		})
	}
}

func TestPG19LockGapSessionAndNamedRole(t *testing.T) {
	// The SQL catalog returns quote_ident(rolname). The row-level control also
	// supplies the unquoted name so text equality alone cannot define provenance.
	for _, role := range []string{"", `"current connection"`, "current connection"} {
		for _, source := range []string{"session", "client"} {
			t.Run(source+"/"+role, func(t *testing.T) {
				t.Parallel()
				f := lockGap19Input{active: []Row{
					{"name": db19Warning, "setting": "on", "source": source, "object": "server"},
					observedLockRow("command line", "64"),
				}}
				if role != "" {
					f.roles = []Row{{"name": db19Warning, "setting": "off", "source": "role",
						"object": role}}
				}
				b := lockGap19Brief(t, f.report(), len(f.roles)+2, true)
				lockGap19Evidence(t, b, db19Issue{db19Warning, "on", source, "server"})
				if role != "" {
					lockGap19Evidence(t, b, db19Issue{db19Warning, "off", "role", role})
				}
				lockGap19Blockers(t, b, len(f.roles))
			})
		}
	}
}

func TestPG19LockGapStartupAndStored(t *testing.T) {
	for _, n := range []int{0, 1, MaxRows + 1} {
		t.Run(fmt.Sprintf("stored=%d", n), func(t *testing.T) {
			t.Parallel()
			f := lockGap19Input{routines: n, files: []Row{
				{"name": "io_workers", "setting": "", "source": "configuration file",
					"object": "server"},
				observedLockRow("configuration file", ""),
			}, active: []Row{observedLockRow("command line", "64")}}
			if n == 1 {
				f.routines = 0
				f.roles = []Row{{"name": db19Warning, "setting": "on", "source": "role",
					"object": "sample"}}
			}
			b := lockGap19Brief(t, f.report(), n+3, true)
			lockGap19Evidence(t, b, db19Issue{"io_workers", "", "configuration file", "server"})
			lockGap19Evidence(t, b, db19Issue{briefLockName, "", "configuration file", "server"})
			lockGap19Evidence(t, b, db19Issue{briefLockName, "64", "command line", "server"})
			if b.Settings.Incomplete || !strings.Contains(b.Settings.Reason, "startup") ||
				!strings.Contains(b.Settings.Reason, "io_workers") {
				t.Errorf("lost the separate startup risk: %+v", b.Settings)
			}
			if n == 0 {
				lockGap19Blockers(t, b, 0)
				return
			}
			lockGap19Blockers(t, b, n+1)
			title := strings.ToLower(b.Blockers.Items[0].Title)
			if !strings.Contains(title, "setting") ||
				(strings.Contains(title, "stored") || strings.Contains(title, "restore")) &&
					!strings.Contains(title, "startup") {
				t.Errorf("startup and stored settings need an accurate combined label: %q", title)
			}
		})
	}
}

func lockGap19Reopen(t *testing.T, b Brief) Brief {
	t.Helper()
	doc, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("encode a partial U6 plan: %v", err)
	}
	saved := SavedChecklists{Database: b.Database, Current: 19, Method: PGUpgrade}
	rev := ChecklistRevision{ID: 3, StoredAt: b.BuiltAt, Hash: b.Hash}
	if err := saved.add(rev, doc, rev.ID); err != nil {
		t.Fatalf("open selected U6 revision: %v", err)
	}
	if !slices.Equal(saved.Checklist, b.Checklist) || len(saved.Revisions) != 1 ||
		saved.Revisions[0].ID != rev.ID || saved.Revisions[0].Hash != b.Hash {
		t.Fatalf("revision or steps changed on read: %+v", saved)
	}
	return Brief{Checklist: saved.Checklist}
}

func TestPG19LockGapSavedNextStart(t *testing.T) {
	for _, n := range []int{0, 1} {
		t.Run(fmt.Sprintf("routines=%d", n), func(t *testing.T) {
			t.Parallel()
			f := lockGap19Input{routines: n, active: []Row{
				observedLockRow("configuration file", "64"),
			}}
			b := lockGap19Brief(t, f.report(), n+1, true)
			lockGap19Blockers(t, b, n)
			lockGap19Evidence(t, b, db19Issue{briefLockName, "", "configuration file", "server"})
			if !b.Settings.Incomplete || b.Settings.SQLState != "" ||
				!strings.Contains(b.Settings.Reason, "next start") ||
				!slices.Equal(b.Blockers.Unknown, []string{"U6"}) {
				t.Fatalf("live U6 lost the missing file entry: %+v", b.Settings)
			}
			reopened := lockGap19Reopen(t, b)
			requireLockRehearsal(t, reopened)
			first := stepIndex(t, reopened, "resolve_blockers")
			d := strings.ToLower(first.Detail)
			if first.Owner != "operator" || !strings.Contains(d, "u6") ||
				!strings.Contains(d, "active") || !strings.Contains(d, "file") ||
				(!strings.Contains(d, "next start") && !strings.Contains(d, "restart")) ||
				strings.Contains(d, "64") || strings.Contains(d, NoBlockersFound) {
				t.Errorf("saved U6 must explain the missing file and next start check: %q", d)
			}
		})
	}
}
