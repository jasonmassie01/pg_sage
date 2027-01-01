package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// Only the CLI formatter is under test. Independent fixtures run in parallel.
// The isolated source-copy rehearsals exercise the real CLI against PostgreSQL.
func copyEvidenceFixture() upgradecheck.CopyReport {
	r := upgradecheck.CopyReport{
		SourceMajor: 18, TargetMajor: 19, Status: upgradecheck.Unknown, Required: 3,
		Problem: "Scan interrupted. Check the copy and repeat the full scan.",
	}
	for i, name := range []string{"template1", "postgres", "orders\n\"Q4\""} {
		d := upgradecheck.CopyDatabase{Name: name, OID: uint32(i + 1)}
		for _, id := range []string{"database_defaults", "routine_settings", "casts", "network_keys"} {
			d.Checks = append(d.Checks, upgradecheck.Check{ID: id, Status: upgradecheck.Pass})
		}
		r.Databases = append(r.Databases, d)
	}
	return r
}

func copyEvidenceText(t *testing.T, r upgradecheck.CopyReport, want int) string {
	t.Helper()
	var out bytes.Buffer
	if exit := writeCopyReport(&out, r, false); exit != want {
		t.Errorf("text exit %d, want %d\n%s", exit, want, out.String())
	}
	if !strings.HasPrefix(out.String(), r.Summary()+"\n") {
		t.Errorf("lost the first action in %s", out.String())
	}
	return out.String()
}

func checkMemberCounts(t *testing.T, r upgradecheck.CopyReport, out string, counts ...int) {
	t.Helper()
	if strings.Count(out, "of 4 local checks completed") != len(counts) {
		t.Errorf("want %d opening members in %s", len(counts), out)
	}
	for i, n := range counts {
		db := r.Databases[i]
		line := fmt.Sprintf("Database %q — %d of 4 local checks completed.", db.Name, n)
		if strings.Count(out, line) != 1 || !strings.Contains(out, db.Gap) {
			t.Errorf("want %q and gap %q in %s", line, db.Gap, out)
		}
	}
}

func TestUpgradeCopyEvidenceClosing(t *testing.T) {
	t.Parallel()
	r := copyEvidenceFixture()
	out := copyEvidenceText(t, r, 2)
	checkMemberCounts(t, r, out, 4, 4, 4)
	if !strings.Contains(out, "Closing inventory") || strings.Contains(out, "orders\n") ||
		strings.Contains(out, "no blockers") || strings.Count(out, r.Problem) != 1 {
		t.Errorf("lost interruption, unsafe name or misleading clearance in %s", out)
	}

	r.Problem = ""
	r.Complete, r.Status = true, upgradecheck.Pass
	out = copyEvidenceText(t, r, 0)
	if strings.Contains(out, "Closing inventory") || strings.Contains(out, "Database \"") {
		t.Errorf("clean copy got interruption details in %s", out)
	}
}

func TestUpgradeCopyEvidencePartial(t *testing.T) {
	t.Parallel()
	r := copyEvidenceFixture()
	d := &r.Databases[1]
	d.Checks = d.Checks[:3]
	d.Checks[2].Status = upgradecheck.Unknown
	d.Checks[2].Reason = "Catalog read interrupted."
	d.Gap = "Missing checks (casts, network_keys)."
	r.Databases[2].Checks = []upgradecheck.Check{}
	r.Databases[2].Gap = "Stopped before this database. Repeat the scan."
	out := copyEvidenceText(t, r, 2)
	checkMemberCounts(t, r, out, 4, 2, 0)
	if !strings.Contains(out, d.Checks[2].Reason) || !strings.Contains(out, "Closing inventory") {
		t.Errorf("missing interrupted read in %s", out)
	}

	// An incomplete member can coexist with a successful closing inventory.
	r.Problem = ""
	r.Databases[2].Gap = "Closed database. Check it on the copy."
	r.Databases[2].BlocksUpgrade, r.Status = true, upgradecheck.Block
	out = copyEvidenceText(t, r, 2)
	checkMemberCounts(t, r, out, 4, 2, 0)
	if strings.Contains(out, "Closing inventory") {
		t.Errorf("local gaps misreported as an interruption in %s", out)
	}
}

func copyCastEvidence() upgradecheck.CopyReport {
	r := copyEvidenceFixture()
	r.Status, r.Blockers = upgradecheck.Block, 1
	r.Databases[2].Checks[2] = upgradecheck.Check{
		ID: "casts", Title: "Casts between uuid and bytea", Total: 1,
		Status: upgradecheck.Block, Reason: "Resolve the cast.",
		Rows:   []upgradecheck.Row{{"kind": "cast", "object": "uuid AS bytea"}},
		Totals: map[string]int{"cast": 1},
	}
	return r
}

func TestUpgradeCopyEvidenceBlocker(t *testing.T) {
	t.Parallel()
	r := copyCastEvidence()
	r.ClosingConflicts = []upgradecheck.CopyDatabase{{
		Name: "late", OID: 8, Gap: "New state blocks pg_upgrade.", BlocksUpgrade: true,
	}}
	r.Problem = "Database inventory changed. Repeat on an unchanged copy."
	out := copyEvidenceText(t, r, 2)
	checkMemberCounts(t, r, out, 4, 4, 4)
	for _, want := range []string{r.Problem, "uuid AS bytea", "Resolve the cast.",
		`Database "late" — New state blocks pg_upgrade.`, "scan incomplete"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if got := writeCopyReport(copyOutputFailure{}, r, false); got != 74 {
		t.Errorf("failed text output returned %d, want 74", got)
	}
}

func TestUpgradeCopyEvidenceScope(t *testing.T) {
	t.Parallel()
	r := copyCastEvidence()
	complete := r
	complete.Complete, complete.Problem = true, ""
	clean := copyEvidenceFixture()
	clean.Complete, clean.Problem, clean.Status = true, "", upgradecheck.Pass
	empty := upgradecheck.CopyReport{Status: upgradecheck.Unknown, Problem: r.Problem}
	for _, tc := range []struct {
		report upgradecheck.CopyReport
		exit   int
	}{{complete, 1}, {r, 2}, {clean, 0}, {empty, 2}} {
		var buf bytes.Buffer
		if exit := writeCopyReport(&buf, tc.report, true); exit != tc.exit {
			t.Errorf("JSON exit %d, want %d", exit, tc.exit)
		}
		var saved struct {
			upgradecheck.CopyReport
			Summary string `json:"summary"`
			Scope   string `json:"scope"`
		}
		if err := json.Unmarshal(buf.Bytes(), &saved); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(saved.CopyReport, tc.report) || saved.Summary != tc.report.Summary() {
			t.Errorf("changed evidence or first action in %s", buf.String())
		}
		out := copyEvidenceText(t, tc.report, tc.exit)
		for _, term := range []string{"local defaults", "routines", "uuid/bytea casts",
			"network keys", "shared objects", "source files", "target behavior separately"} {
			if !strings.Contains(saved.Scope, term) || !strings.Contains(out, term) {
				t.Errorf("scope missing %q in JSON %q or text %s", term, saved.Scope, out)
			}
		}
		if tc.report.Required == 0 && (strings.Contains(out, "Closing inventory") ||
			strings.Contains(out, "checks completed")) {
			t.Errorf("implied an opening inventory in %s", out)
		}
	}
}
