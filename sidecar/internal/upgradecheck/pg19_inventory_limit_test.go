package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A matching peer offers exactly the first 1,000 versions. The additional
// source row signals overflow and has no entry on the peer.
func limitFacts(n int) briefFacts {
	f := briefFacts{available: map[string][]string{}}
	for i := 1; i <= n; i++ {
		e := extension{name: fmt.Sprintf("trial_%04d", i), version: "1.0"}
		f.installed = append(f.installed, e)
		if i <= 1000 {
			f.available[e.name] = []string{"1.0"}
		}
	}
	return f
}

func limitReport(c Check) Report {
	r := Report{SourceMajor: 18, SourceVersionNum: 180007, TargetDatabase: "peer",
		Target: Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}}
	for _, spec := range checks() {
		got := Check{Status: Pass}
		if spec.id == "U2" {
			got = c
		}
		got.ID, got.Title = spec.id, spec.title
		r.Checks = append(r.Checks, got)
	}
	return r
}

func limitView(t *testing.T, f briefFacts) (Check, Brief) {
	t.Helper()
	in := input{opts: Options{brief: &f}}
	c, err := checkExtensions(context.Background(), nil, in)
	if err != nil {
		t.Fatalf("U2 could not use the observed extensions: %v", err)
	}
	r := limitReport(c)
	if f.available == nil {
		r.TargetDatabase = ""
	}
	return c, newBrief(r, f, BriefOptions{})
}

func limitReason(t *testing.T, where, reason string) {
	t.Helper()
	text := strings.ReplaceAll(strings.ToLower(reason), ",", "")
	cues := []string{"first ", "more ", "over ", "limit", "beyond", "exceed", "incomplete",
		"truncat", "additional", "remaining", "unchecked", "partial"}
	gap := slices.ContainsFunc(cues, func(cue string) bool { return strings.Contains(text, cue) })
	if !gap || !strings.Contains(text, "1000") || strings.Contains(text, "every installed") ||
		strings.Contains(text, "no extensions") || strings.Contains(text, "trial_1001") {
		t.Errorf("%s must explain incomplete inventory at 1,000: %q", where, reason)
	}
}

func limitGap(t *testing.T, c Check, b Brief, status Status, total int) {
	t.Helper()
	if c.Status != status || !c.Incomplete || c.Total != total || c.SQLState != "" ||
		len(c.Rows) != min(50, total) {
		t.Errorf("U2 got %s incomplete=%t total=%d rows=%d state=%q, want %s incomplete and %d",
			c.Status, c.Incomplete, c.Total, len(c.Rows), c.SQLState, status, total)
	}
	limitReason(t, "U2", c.Reason)
	path := b.ExtensionPath
	if path.State != SectionUnknown || len(path.Items) != 1000 || path.SQLState != "" {
		t.Fatalf("path state=%s, count=%d, SQLSTATE=%q", path.State, len(path.Items), path.SQLState)
	}
	limitReason(t, "extension path", path.Reason)
	for i, item := range path.Items {
		if item.Extension != fmt.Sprintf("trial_%04d", i+1) || item.InstalledVersion != "1.0" {
			t.Fatalf("incorrect path entry %d: %+v", i+1, item)
		}
	}
	first := stepIndex(t, b, "resolve_blockers")
	next := stepIndex(t, b, "extension_path")
	if b.Blockers.State != SectionUnknown || !slices.Equal(b.Blockers.Unknown, []string{"U2"}) ||
		!strings.Contains(strings.ToLower(b.Blockers.Summary), "incomplete") ||
		strings.Contains(b.Blockers.Summary, NoBlockersFound) ||
		first.Owner != "operator" || !strings.Contains(first.Detail, "U2") ||
		strings.Contains(first.Detail, NoBlockersFound) || next.Owner != "operator" ||
		!strings.Contains(next.Detail, path.Reason) || !strings.Contains(next.Detail, "trial_0010") ||
		strings.Contains(next.Detail, "trial_0011") || !strings.Contains(next.Detail, "990 more") {
		t.Errorf("U2 gap missing or unbounded: %q / %q / %q",
			b.Blockers.Summary, first.Detail, next.Detail)
	}
	blocks := b.Blockers.Items
	if status == Block {
		if len(blocks) != 1 || blocks[0].Check != "U2" || blocks[0].Total != total ||
			blocks[0].Reason != c.Reason || !strings.Contains(b.Blockers.Summary, "1 confirmed") {
			t.Errorf("confirmed U2 evidence missing: %+v", b.Blockers)
		}
	} else if len(blocks) != 0 {
		t.Errorf("invented a confirmed blocker: %+v", blocks)
	}
	limitFinding(t, c, status, total)
}

func limitFinding(t *testing.T, c Check, status Status, total int) {
	t.Helper()
	out := Findings(limitReport(c))
	if len(out) != 1 {
		t.Fatalf("got %d advisory findings, want one incomplete U2", len(out))
	}
	d := out[0].Detail
	rows, ok := d["rows"].([]any)
	if d["check"] != "U2" || d["status"] != string(status) || d["total"] != total ||
		d["incomplete"] != true || d["reason"] != c.Reason || !ok ||
		len(rows) != min(50, total) || out[0].RecommendedSQL != "" {
		t.Errorf("incorrect U2 finding: status=%v total=%v gap=%v rows=%d",
			d["status"], d["total"], d["incomplete"], len(rows))
	}
}

// These parallel tests share no mutable fixtures. The SQL case observes actual
// source limits and target arguments independently of this rendering exercise.
func TestPG19InventoryLimitBoundary(t *testing.T) {
	t.Parallel()
	var complete string
	for _, n := range []int{0, 999, 1000, 1001, 1000} {
		c, b := limitView(t, limitFacts(n))
		if n == 1001 {
			limitGap(t, c, b, Unknown, 0)
			if b.Hash == "" || b.Hash == complete {
				t.Errorf("overflow must change the saved brief content")
			}
			for _, item := range b.ExtensionPath.Items {
				if item.Blocker || !strings.HasPrefix(item.Path, "carried") ||
					!slices.Equal(item.TargetVersions, []string{"1.0"}) {
					t.Fatalf("lost known version on partial inventory: %+v", item)
				}
			}
			continue
		}
		if c.Status != Pass || c.Incomplete || c.Total != 0 || len(c.Rows) != 0 ||
			b.ExtensionPath.State != SectionKnown || len(b.ExtensionPath.Items) != n ||
			b.Blockers.State != SectionKnown || b.Blockers.Summary != NoBlockersFound ||
			len(b.Blockers.Unknown) != 0 || len(Findings(limitReport(c))) != 0 {
			t.Errorf("n=%d: U2=%s path=%s items=%d blockers=%q", n, c.Status,
				b.ExtensionPath.State, len(b.ExtensionPath.Items), b.Blockers.Summary)
		}
		if n == 1000 {
			if b.Hash == "" || (complete != "" && b.Hash != complete) {
				t.Error("recovered inventory differs from the original complete observation")
			}
			complete = b.Hash
		}
	}
}

func TestPG19InventoryLimitEvidence(t *testing.T) {
	t.Parallel()
	f := limitFacts(1001)
	f.available["trial_1000"] = []string{"1.1"}
	c, b := limitView(t, f)
	limitGap(t, c, b, Warn, 1)
	last := b.ExtensionPath.Items[999]
	if len(c.Rows) != 1 || c.Rows[0]["extension"] != "trial_1000" ||
		c.Rows[0]["target"] != "offers 1.1" || !strings.Contains(c.Reason, "ALTER EXTENSION") ||
		last.Blocker || !slices.Equal(last.TargetVersions, []string{"1.1"}) ||
		!strings.Contains(last.Path, "1.1") || strings.HasPrefix(last.Path, "carried") {
		t.Errorf("lost the last retained version warning: %+v %+v", c, last)
	}
	delete(f.available, "trial_0002")
	c, b = limitView(t, f)
	limitGap(t, c, b, Block, 2)
	if len(c.Rows) != 2 || c.Rows[0]["extension"] != "trial_0002" ||
		c.Rows[0]["target"] != "not available" || c.Rows[1]["target"] != "offers 1.1" ||
		!b.ExtensionPath.Items[1].Blocker || b.ExtensionPath.Items[999].Blocker {
		t.Errorf("partial inventory lost mixed evidence: %+v", c)
	}
	f.available = nil
	f.availableWhy = "no target_database was named"
	c, b = limitView(t, f)
	limitGap(t, c, b, Unknown, 1000)
	if !strings.Contains(c.Reason, f.availableWhy) ||
		!strings.Contains(b.ExtensionPath.Reason, f.availableWhy) {
		t.Errorf("peer and inventory are both unresolved: %q / %q", c.Reason, b.ExtensionPath.Reason)
	}
	for i, row := range c.Rows {
		if row["extension"] != fmt.Sprintf("trial_%04d", i+1) ||
			row["installed_version"] != "1.0" || row["target"] != "" {
			t.Fatalf("wrong unverified row %d: %v", i+1, row)
		}
	}
	for _, item := range b.ExtensionPath.Items {
		if item.Blocker || len(item.TargetVersions) != 0 || item.Path != "unknown" {
			t.Fatalf("unobserved target produced evidence: %+v", item)
		}
	}
}

func TestPG19InventoryLimitReadError(t *testing.T) {
	t.Parallel()
	// An interrupted read invalidates even a full buffer of plausible rows.
	f := limitFacts(1001)
	f.installedErr = &pgconn.PgError{Code: "57014", Message: "read canceled"}
	c, err := checkExtensions(context.Background(), nil, input{opts: Options{brief: &f}})
	if !errors.Is(err, f.installedErr) || len(c.Rows) != 0 || c.Total != 0 {
		t.Fatalf("source error must discard partial rows: %v, count=%d", err, c.Total)
	}
	c = unknownFrom(check{id: "U2", title: "Extensions available on the target"}, err)
	b := newBrief(limitReport(c), f, BriefOptions{})
	if c.Status != Unknown || c.SQLState != "57014" || b.ExtensionPath.State != SectionUnknown ||
		b.ExtensionPath.SQLState != "57014" || len(b.ExtensionPath.Items) != 0 ||
		!slices.Equal(b.Blockers.Unknown, []string{"U2"}) || len(b.Blockers.Items) != 0 {
		t.Errorf("an interrupted read was presented as usable: %+v / %+v", c, b.Blockers)
	}
}
