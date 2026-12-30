package upgradecheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	briefLockName = "max_locks_per_transaction"
	briefLockGap  = "Could not check routine defaults."
)

// Independent reports exercise BuildBrief's pure composition in parallel.
// Catalog reads and database persistence belong to the separate server cases.
type lockBriefCase struct {
	stored  int
	file    bool
	command string
	gap     bool
}

func (f lockBriefCase) report(major int) Report {
	r := Report{Database: "example", SourceMajor: major, SourceVersionNum: major * 10000,
		CheckedAt: briefNow, Target: Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}}
	for _, spec := range checks() {
		c := Check{ID: spec.id, Title: spec.title, Status: Pass, Rows: []Row{}}
		if c.ID == "U6" {
			f.settings(&c, r.Target)
		}
		r.Checks = append(r.Checks, c)
	}
	return r
}

func (f lockBriefCase) settings(c *Check, target Target) {
	// Each stored source is already capped, but its window count is exact.
	roles := make([]Row, min(f.stored, MaxRows))
	for i := range roles {
		roles[i] = Row{"name": db19Warning, "source": "role", "setting": "on",
			"object": fmt.Sprintf("sample%d", i)}
	}
	var files, active []Row
	if f.file {
		files = []Row{{"name": briefLockName, "source": "configuration file",
			"object": "server", "setting": ""}}
	}
	if f.command != "" {
		active = []Row{{"name": briefLockName, "source": "command line",
			"object": "server", "setting": f.command}}
	}
	if f.gap {
		c.gap(briefLockGap, &pgconn.PgError{Code: "57014"})
	}
	c.Total = f.stored + len(files) + len(active)
	if c.Total > 0 {
		notes := map[string]string{db19Warning: "Reset before upgrading."}
		settingVerdict(c, target, notes, roles, nil, files, active)
	}
}

func requireLockRehearsal(t *testing.T, b Brief) {
	t.Helper()
	s := stepIndex(t, b, "rehearsal")
	d := strings.ToLower(s.Detail)
	if !orderedChecklist(b.Checklist) || s.Owner != "operator" ||
		strings.Count(d, briefLockName) != 1 || !strings.Contains(d, "copy") ||
		!strings.Contains(d, "workload") || !strings.Contains(d, "pg_column_compression") ||
		(!strings.Contains(d, "peak") && !strings.Contains(d, "busiest")) ||
		(!strings.Contains(d, "lock space") && !strings.Contains(d, "lock capacity")) {
		t.Errorf("want one peak workload check on the copy beside compression: %+v", s)
	}
	for _, bad := range []string{"remove", "replace", "reset", "double", "set " + briefLockName,
		"prevent startup", "fail to start", "will not start", briefLockName + "="} {
		if strings.Contains(d, bad) {
			t.Errorf("unexpected instruction %q in rehearsal: %s", bad, s.Detail)
		}
	}
	for _, step := range b.Checklist {
		if step.Step != "rehearsal" && strings.Contains(step.Title+" "+step.Detail, briefLockName) {
			t.Errorf("unexpected lock action outside rehearsal: %+v", step)
		}
	}
}

func rejectBriefLock(t *testing.T, text string) {
	t.Helper()
	for _, term := range []string{briefLockName, "lock space", "lock capacity"} {
		if strings.Contains(strings.ToLower(text), term) {
			t.Errorf("unexpected %q outside the lock advisory: %s", term, text)
		}
	}
}

func TestPG19LockBriefPhysical(t *testing.T) {
	for major := 14; major <= 18; major++ {
		t.Run(fmt.Sprintf("PG%d", major), func(t *testing.T) {
			t.Parallel()
			for _, f := range []lockBriefCase{
				{file: true}, {command: "64"}, {command: "512"}, {file: true, command: "96"},
			} {
				b := newBrief(f.report(major), briefFacts{}, BriefOptions{})
				requireLockRehearsal(t, b)
				if b.Settings == nil || b.Settings.Status != Warn || b.Settings.Incomplete ||
					b.Blockers.State != SectionKnown || len(b.Blockers.Items) != 0 ||
					b.Blockers.Summary != NoBlockersFound ||
					stepIndex(t, b, "resolve_blockers").Detail != NoBlockersFound {
					t.Errorf("%+v turned an advisory into a blocker or gap: %+v", f, b.Blockers)
				}
			}
		})
	}
}

func TestPG19LockBriefMixed(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   lockBriefCase
		rows int
	}{
		{"one", lockBriefCase{stored: 1, file: true}, 2},
		{"two sources", lockBriefCase{stored: 2, file: true, command: "64"}, 4},
		{"at limit", lockBriefCase{stored: MaxRows, command: "96"}, MaxRows + 1},
		{"over limit", lockBriefCase{stored: MaxRows + 17, file: true, command: "96"},
			MaxRows + 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newBrief(tc.in.report(18), briefFacts{}, BriefOptions{})
			requireLockRehearsal(t, b)
			requireStoredBlocker(t, b, tc.in.stored)
			if b.Settings == nil || b.Settings.Status != Block || b.Settings.Total != tc.rows ||
				len(b.Settings.Rows) != min(tc.rows, MaxRows) || b.Settings.Incomplete ||
				b.Blockers.State != SectionKnown || b.Blockers.Summary != "1 blocker" {
				t.Errorf("mixed report lost its full count of %d or bounded sample", tc.rows)
			}
		})
	}
}

func requireStoredBlocker(t *testing.T, b Brief, n int) {
	t.Helper()
	if len(b.Blockers.Items) != 1 {
		t.Fatalf("want one blocking check, got %+v", b.Blockers)
	}
	bl := b.Blockers.Items[0]
	rejectBriefLock(t, bl.Title+" "+bl.Reason)
	first := stepIndex(t, b, "resolve_blockers").Detail
	reason := strings.ToLower(bl.Reason)
	if bl.Check != "U6" || bl.Total != n || !strings.Contains(bl.Reason, db19Warning) ||
		!strings.Contains(reason, "restore") ||
		(!strings.Contains(reason, "remove") && !strings.Contains(reason, "reset")) ||
		!strings.Contains(first, "U6") || !strings.Contains(first, fmt.Sprintf("(%d)", n)) {
		t.Errorf("want %d stored restore blockers, got %+v and %q", n, bl, first)
	}
}

func TestPG19LockBriefPartial(t *testing.T) {
	for _, n := range []int{0, MaxRows + 7} {
		f := lockBriefCase{stored: n, file: true, gap: true}
		b := newBrief(f.report(18), briefFacts{}, BriefOptions{})
		requireLockRehearsal(t, b)
		first := stepIndex(t, b, "resolve_blockers").Detail
		if b.Settings == nil || !b.Settings.Incomplete || b.Settings.SQLState != "57014" ||
			!strings.Contains(b.Settings.Reason, briefLockGap) || b.Settings.Total != n+1 ||
			b.Blockers.State != SectionUnknown || !slices.Equal(b.Blockers.Unknown, []string{"U6"}) ||
			!strings.Contains(first, "U6") || strings.Contains(first, NoBlockersFound) ||
			!strings.Contains(strings.ToLower(b.Blockers.Summary), "incomplete") {
			t.Fatalf("lost U6 read gap with %d stored blockers: %+v, %q", n, b.Blockers, first)
		}
		if n > 0 {
			requireStoredBlocker(t, b, n)
		} else if len(b.Blockers.Items) != 0 || b.Settings.Status != Warn {
			t.Errorf("partial warning became a blocker: %+v", b.Blockers)
		}
	}
}

func TestPG19LockBriefControls(t *testing.T) {
	missing := lockBriefCase{}.report(18)
	missing.Checks = nil
	b := newBrief(missing, briefFacts{}, BriefOptions{})
	if b.Settings != nil {
		t.Errorf("invented missing settings evidence: %+v", b.Settings)
	}
	rejectBriefLock(t, stepIndex(t, b, "rehearsal").Detail)
	for _, f := range []lockBriefCase{{}, {gap: true}, {stored: 1}} {
		b := newBrief(f.report(18), briefFacts{}, BriefOptions{})
		for _, s := range b.Checklist {
			rejectBriefLock(t, s.Title+" "+s.Detail)
		}
		if f.stored > 0 {
			requireStoredBlocker(t, b, f.stored)
		}
	}
	// A retained row from a different route cannot authorize an advisory.
	for _, tc := range []struct {
		from, to int
		method   string
	}{
		{13, 19, PGUpgrade}, {17, 18, PGUpgrade}, {19, 19, PGUpgrade},
		{18, 19, Logical}, {18, 19, BlueGreen},
	} {
		r := lockBriefCase{file: true}.report(tc.from)
		r.Target.Major, r.Target.Method = tc.to, tc.method
		b := newBrief(r, briefFacts{}, BriefOptions{})
		for _, s := range b.Checklist {
			rejectBriefLock(t, s.Title+" "+s.Detail)
		}
	}
}

func TestPG19LockBriefHistory(t *testing.T) {
	build := func(f lockBriefCase, delay time.Duration) Brief {
		r := f.report(18)
		r.CheckedAt = r.CheckedAt.Add(delay)
		return newBrief(r, briefFacts{}, BriefOptions{})
	}
	clean := build(lockBriefCase{}, 0)
	with := build(lockBriefCase{file: true}, time.Second)
	repeat := build(lockBriefCase{file: true}, 2*time.Second)
	back := build(lockBriefCase{}, 3*time.Second)
	if clean.Hash == "" || clean.Hash == with.Hash || with.Hash != repeat.Hash ||
		back.Hash != clean.Hash || with.Hash != briefHash(with) {
		t.Errorf("expected stable clean/advice/advice/clean history: %q %q %q %q",
			clean.Hash, with.Hash, repeat.Hash, back.Hash)
	}
	// Settings alone can change the hash even with a missing checklist action.
	stale := with
	stale.Checklist = slices.Clone(with.Checklist)
	for i, step := range stale.Checklist {
		if step.Step == "rehearsal" {
			stale.Checklist[i] = stepIndex(t, clean, "rehearsal")
		}
	}
	if briefHash(stale) == with.Hash {
		t.Error("removing the checklist action alone left the hash unchanged")
	}
	data, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	out := SavedChecklists{Database: with.Database, Current: 19, Method: PGUpgrade}
	row := ChecklistRevision{ID: 1, StoredAt: with.BuiltAt, Hash: with.Hash}
	if err := out.add(row, data, row.ID); err != nil {
		t.Fatalf("read saved checklist: %v", err)
	}
	if !slices.Equal(out.Checklist, with.Checklist) {
		t.Fatalf("saved checklist changed on read: %+v", out.Checklist)
	}
	requireLockRehearsal(t, Brief{Checklist: out.Checklist})
}
