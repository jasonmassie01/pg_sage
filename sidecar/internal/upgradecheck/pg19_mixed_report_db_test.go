package upgradecheck

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// These are report values, with no shared state. U6 belongs in both lists
// only when it has a confirmed blocker. U4 and U7 belong in just one each.
func TestPG19MixedReportFindings(t *testing.T) {
	for _, status := range []Status{Warn, Block} {
		t.Run(string(status), func(t *testing.T) {
			u6 := Check{ID: "U6", Title: "Settings", Status: status, Total: 2,
				Reason: "Review two settings.", Rows: []Row{
					{"name": db19Warning}, {"name": db19Mode},
				}}
			u6.gap("First read failed.", &pgconn.PgError{Code: "22012"})
			u6.gap("Second read failed.", &pgconn.PgError{Code: "22P02"})
			const why = "Review two settings. First read failed. Second read failed."
			if u6.Status != status || !u6.Incomplete || u6.SQLState != "22012" ||
				u6.Reason != why || u6.Total != 2 || len(u6.Rows) != 2 {
				t.Fatalf("lost settings evidence after two read errors: %+v", u6)
			}
			r := Report{Database: "example", SourceMajor: 18, SourceVersionNum: 180007,
				Target: Target{Major: 19, Method: PGUpgrade}, Checks: []Check{
					{ID: "U1", Status: Pass}, {ID: "U2", Status: Pass}, {ID: "U3", Status: Pass},
					{ID: "U4", Title: "Checksums", Status: Block, Total: 1,
						Reason: "Mismatch.",
						Rows:   []Row{{"data_checksums": "off"}}},
					{ID: "U5", Status: Pass}, u6,
					{ID: "U7", Title: "Support", Status: Unknown,
						Reason: "No dates."},
				}}
			mixed19Findings(t, r)
			want := BlockerSection{
				Section: Section{State: SectionUnknown,
					Reason: "Verify U6 Settings, U7 Support before upgrading."},
				Unknown: []string{"U6", "U7"},
				Summary: "Checks incomplete with 1 confirmed blocker",
				Items:   []Blocker{{"U4", "Checksums", "Mismatch.", 1}},
			}
			resolve := " Resolve U4 Checksums (1)."
			if status == Block {
				want.Items = append(want.Items, Blocker{"U6", "Settings", why, 2})
				want.Summary = "Checks incomplete with 2 confirmed blockers"
				resolve = " Resolve U4 Checksums (1), U6 Settings (2)."
			}
			b := newBrief(r, briefFacts{}, BriefOptions{})
			mixed19Plan(t, b, want, "Checks incomplete. "+want.Reason+resolve, false)
		})
	}
}

func mixed19Findings(t *testing.T, r Report) {
	t.Helper()
	findings := Findings(r)
	if c := r.ClusterSettings; c != nil {
		// Cluster-wide findings have their own wire section outside U1 through U7.
		r.Checks = append(slices.Clone(r.Checks), Check{ID: clusterSettingsKey,
			Status: Unknown, Incomplete: true, Reason: c.Reason})
	}
	seen := map[string]bool{}
	for _, f := range findings {
		id, _ := f.Detail["check"].(string)
		c := mustCheck(t, r, id)
		severity := "info"
		if c.Status == Block {
			severity = "warning"
		}
		gap, partial := f.Detail["incomplete"]
		code, hasCode := f.Detail["sqlstate"]
		if seen[id] || c.Status == Pass || f.Severity != severity ||
			f.Recommendation != c.Reason || f.Detail["reason"] != c.Reason ||
			f.Detail["status"] != string(c.Status) || f.Detail["total"] != c.Total ||
			partial != c.Incomplete || (partial && gap != true) ||
			hasCode != (c.SQLState != "") || (hasCode && code != c.SQLState) {
			t.Fatalf("%s finding %s %q %+v, expected %+v",
				id, f.Severity, f.Recommendation, f.Detail, c)
		}
		rows, ok := f.Detail["rows"].([]any)
		if !ok || len(rows) != len(c.Rows) {
			t.Fatalf("%s finding lost evidence rows: %+v", id, f.Detail["rows"])
		}
		for i, row := range c.Rows {
			got, ok := rows[i].(map[string]any)
			if !ok || len(got) != len(row) {
				t.Fatalf("%s row %d = %v, want %v", id, i, rows[i], row)
			}
			for k, v := range row {
				if got[k] != v {
					t.Fatalf("%s row %d %s = %v, want %q", id, i, k, got[k], v)
				}
			}
		}
		seen[id] = true
	}
	for _, c := range r.Checks {
		if seen[c.ID] != (c.Status != Pass) {
			t.Fatalf("%s %s produced finding=%t", c.ID, c.Status, seen[c.ID])
		}
	}
}

func mixed19Plan(t *testing.T, b Brief, want BlockerSection, first string, manual bool) {
	t.Helper()
	if !reflect.DeepEqual(b.Blockers, want) {
		t.Fatalf("blockers %+v, want %+v", b.Blockers, want)
	}
	steps := []string{"resolve_blockers", "extension_path", "reindex_plan", "slot_plan",
		"rehearsal", "cutover", "post_upgrade"}
	if len(b.Checklist) != len(steps) {
		t.Fatalf("got %d steps, want %d", len(b.Checklist), len(steps))
	}
	for i, s := range b.Checklist {
		owner := "operator"
		if steps[i] == "reindex_plan" && !manual {
			owner = "pg_sage"
		}
		if s.Order != i+1 || s.Step != steps[i] || s.Owner != owner ||
			s.Title == "" || s.Detail == "" {
			t.Fatalf("step %d = %+v, want %s for %s", i+1, s, steps[i], owner)
		}
	}
	if got := b.Checklist[0].Detail; got != first {
		t.Fatalf("resolution step %q, want %q", got, first)
	}
}

type mixed19Phase struct {
	name    string
	sql     []string
	status  Status
	partial bool
	total   int
}

// One reader owns these session settings throughout. Concurrent writers
// have a separate test. PostgreSQL 19 must refuse a same-major plan.
func TestPG19MixedReportHistory(t *testing.T) {
	d, _ := clusterSources(t)
	d = saved19Schema(t, d)
	if d.major == 19 {
		db19Refusal(t, d)
		if n := briefRows(t, d); n != 0 {
			t.Fatalf("same-major refusal left %d rows", n)
		}
		return
	}
	if d.major < 14 || d.major > 18 {
		t.Fatalf("expected a PostgreSQL 14 through 19 source, got %d", d.major)
	}
	d = pg19Session(t, d)
	pid := liveSession(t, d)
	var sums string
	if err := d.pool.QueryRow(d.ctx, "SHOW data_checksums").Scan(&sums); err != nil {
		t.Fatalf("read source data checksums: %v", err)
	}
	if sums != "on" && sums != "off" {
		t.Fatalf("unexpected source data_checksums %q", sums)
	}
	const create = "CREATE FUNCTION public.mixed_report() RETURNS int " +
		"LANGUAGE sql SET escape_string_warning TO off AS 'SELECT 3'"
	const reset = "ALTER FUNCTION public.mixed_report() RESET escape_string_warning"
	phases := []mixed19Phase{
		{name: "clean settings", status: Pass},
		{"partial warning", []string{"SET standard_conforming_strings TO on",
			"SET escape_string_warning TO on"}, Warn, true, 1},
		{"partial blocker", []string{create}, Block, true, 2},
		{"complete blocker", []string{"RESET standard_conforming_strings"},
			Block, false, 2},
		{"recovered", []string{"RESET escape_string_warning", reset}, Pass, false, 0},
	}
	var rows []StoredBrief
	var plans []Brief
	for i, phase := range phases {
		t.Logf("PG%d to 19, checksums %s, %s", d.major, sums, phase.name)
		d.exec(t, phase.sql...)
		b := mixed19Build(t, d, phase, sums, i)
		plans = append(plans, b)
		rows = append(rows, saved19First(t, d, b))
		if liveSession(t, d) != pid {
			t.Fatalf("reader changed during %s", phase.name)
		}
	}
	mixed19History(t, d, plans, rows)
}

func mixed19Build(t *testing.T, d liveDB, p mixed19Phase, sums string, i int) Brief {
	t.Helper()
	target := Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}
	now := time.Date(2026, 12, 1, 8, i, 0, 0, time.UTC)
	opts := Options{Now: func() time.Time { return now }}
	r, err := Run(d.ctx, d.pool, target, opts)
	if err != nil || r.Database != d.name || r.SourceMajor != d.major || len(r.Checks) != 7 {
		t.Fatalf("read %s on PG%d: %v, report %+v", p.name, d.major, err, r)
	}
	u4, u6 := mustCheck(t, r, "U4"), mustCheck(t, r, "U6")
	if u4.Title == "" || u6.Title == "" || u6.Reason == "" {
		t.Fatalf("missing check context: %+v, %+v", u4, u6)
	}
	if u4.Total != 1 || len(u4.Rows) != 1 || u4.Rows[0]["data_checksums"] != sums ||
		u4.Incomplete || u4.Reason == "" || (sums == "off" && u4.Status != Block) ||
		(sums == "on" && u4.Status != Pass) {
		t.Fatalf("data_checksums=%s, got %+v", sums, u4)
	}
	if u6.Status != p.status || u6.Incomplete != p.partial || u6.Total != p.total ||
		len(u6.Rows) != p.total || u6.SQLState != "" ||
		strings.Contains(u6.Reason, db19Mode) != p.partial ||
		strings.Contains(u6.Reason, db19Warning) != (p.total > 0) {
		t.Fatalf("settings during %s: %+v", p.name, u6)
	}
	if p.total > 0 && !slices.ContainsFunc(u6.Rows, func(row Row) bool {
		return row["source"] == "session" && row["name"] == db19Warning &&
			row["setting"] == "on" && row["object"] == "server"
	}) {
		t.Fatalf("lost the session warning during %s: %+v", p.name, u6)
	}
	if p.status == Block {
		want := db19Issue{db19Warning, "off", "routine", "public.mixed_report()"}
		db19Evidence(t, u6, want)
	}
	c := r.ClusterSettings
	if c == nil || !c.Incomplete || c.Status != Unknown || c.Total != 0 ||
		c.RoutinesChecked != 1 || c.DatabasesRequired == nil || *c.DatabasesRequired < 2 {
		t.Fatalf("expected a separate incomplete routine inventory: %+v", c)
	}
	mixed19Findings(t, r)
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{Options: opts})
	if err != nil || b.Database != d.name || b.Source.Major != d.major ||
		b.Target.Major != 19 || b.Method != PGUpgrade || !b.BuiltAt.Equal(now) ||
		b.Hash != briefHash(b) || !reflect.DeepEqual(c, b.ClusterSettings) {
		t.Fatalf("build %s: %v, brief %+v", p.name, err, b)
	}
	mixed19GeneratedPlan(t, b, u4, u6)
	return b
}

// The source's checksum setting can leave a blocker even after U6 recovers.
func mixed19GeneratedPlan(t *testing.T, b Brief, u4, u6 Check) {
	t.Helper()
	want := BlockerSection{Section: Section{State: SectionUnknown}, Items: []Blocker{}}
	var names []string
	if u4.Status == Block {
		want.Items = append(want.Items, Blocker{"U4", u4.Title, u4.Reason, 1})
		names = append(names, "U4 "+u4.Title+" (1)")
	}
	label := u6.Title
	if u6.Status == Block {
		// One routine persists. The other observation is a session SET.
		label = "Stored settings to fix before restore"
		if b.Settings == nil || b.Settings.Title != label || b.Settings.Total != 2 ||
			!reflect.DeepEqual(b.Settings.Rows, u6.Rows) {
			t.Fatalf("lost session or routine evidence: %+v", b.Settings)
		}
		want.Items = append(want.Items, Blocker{"U6", label, u6.Reason, 1})
		names = append(names, "U6 "+label+" (1)")
	}
	n := len(names)
	want.Summary = []string{"Checks incomplete",
		"Checks incomplete with 1 confirmed blocker",
		"Checks incomplete with 2 confirmed blockers"}[n]
	var checks []string
	if u6.Incomplete {
		want.Unknown = append(want.Unknown, "U6")
		checks = append(checks, "U6 "+label)
	}
	want.Unknown = append(want.Unknown, clusterSettingsKey)
	checks = append(checks, "settings in other databases")
	want.Reason = "Verify " + strings.Join(checks, ", ") + " before upgrading."
	first := "Checks incomplete. " + want.Reason
	if n > 0 {
		first += " Resolve " + strings.Join(names, ", ") + "."
	}
	first += " " + b.ClusterSettings.Reason
	mixed19Plan(t, b, want, first, true)
}

// Reread every row by ID after recovery. The first and last plans have
// the same content but their build times and persisted IDs must differ.
func mixed19History(t *testing.T, d liveDB, plans []Brief, rows []StoredBrief) {
	t.Helper()
	if n := briefRows(t, d); n != len(plans) {
		t.Fatalf("got %d saved plans, want %d", n, len(plans))
	}
	var hashes []string
	for i, row := range rows {
		if i > 0 && row.ID <= rows[i-1].ID {
			t.Fatalf("phase %d ID %d did not follow %d", i, row.ID, rows[i-1].ID)
		}
		if i == len(rows)-1 {
			if row.Hash != rows[0].Hash || plans[i].BuiltAt.Equal(plans[0].BuiltAt) {
				t.Fatal("expected original content built again after recovery")
			}
		} else if slices.Contains(hashes, row.Hash) {
			t.Fatalf("phase %d repeated an earlier plan before recovery", i)
		}
		hashes = append(hashes, row.Hash)
		saved19Check(t, d, row, plans[i])
	}
}
