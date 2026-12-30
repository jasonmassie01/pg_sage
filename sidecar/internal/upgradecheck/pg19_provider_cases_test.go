package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Microsoft Learn, Major version upgrades in Azure Database for PostgreSQL
// flexible server, updated 2026-12-24. See the extension and TimescaleDB limitations.
// All fixtures are synthetic observed facts. No live provider or DB is involved.
// Parallel tests own their inputs. Storage concurrency has separate database tests.
const azureAll = "age anon hypopg pg_partman pg_repack session_variable"
const azureByPath = "azure_ai azure_local_ai pg_diskann pgrouting semver timescaledb"

func azureTarget(major int) Target {
	return Target{Major: major, Provider: "azure", Method: PGUpgrade}
}

func azureFacts(names string) briefFacts {
	f := briefFacts{available: map[string][]string{}}
	for _, name := range strings.Fields(names) {
		f.installed = append(f.installed, extension{name, "1.0"})
		f.available[name] = []string{"1.0"}
	}
	return f
}

func TestPG19AzureExtensionPaths(t *testing.T) {
	t.Parallel()
	// Enumerate expected paths independently of the production decision logic.
	var missed []string
	for _, pair := range []struct {
		src, dst   int
		additional string
	}{
		{14, 15, "pgrouting"},
		{14, 16, "pgrouting semver"},
		{14, 17, "azure_local_ai pgrouting semver timescaledb"},
		{14, 18, "azure_ai azure_local_ai pg_diskann pgrouting timescaledb"},
		{14, 19, "pgrouting timescaledb"},
		{15, 16, "pgrouting semver"},
		{15, 17, "azure_local_ai pgrouting semver"},
		{15, 18, "azure_ai azure_local_ai pg_diskann pgrouting"},
		{15, 19, "pgrouting timescaledb"},
		{16, 17, "azure_local_ai semver"},
		{16, 18, "azure_ai azure_local_ai pg_diskann pgrouting"},
		{16, 19, "timescaledb"},
		{17, 18, "azure_ai azure_local_ai pg_diskann pgrouting"},
		{17, 19, "timescaledb"},
		{18, 19, "timescaledb"},
	} {
		blocked := strings.Fields(azureAll + " " + pair.additional)
		for _, name := range strings.Fields(azureAll + " " + azureByPath) {
			f := azureFacts(name)
			c, b := azureView(t, pair.src, azureTarget(pair.dst), f)
			if slices.Contains(blocked, name) {
				if c.Status != Block {
					s := fmt.Sprintf("%d->%d %s", pair.src, pair.dst, name)
					missed = append(missed, s)
					continue
				}
				azureBlocked(t, c, b, 1, 1)
				azureExample(t, c, b, name, true)
			} else {
				azureClear(t, c, b)
			}
		}
	}
	if n := len(missed); n > 0 {
		t.Errorf("U2 missed %d Azure blocks, including %v", n, missed[:min(5, n)])
	}
}

func TestPG19AzureExtensionScope(t *testing.T) {
	t.Parallel()
	for _, dst := range []int{17, 18, 19} {
		for _, target := range []Target{
			{Major: dst, Provider: "self-managed", Method: PGUpgrade},
			{Major: dst, Provider: "rds", Method: PGUpgrade},
			{Major: dst, Provider: "aurora", Method: PGUpgrade},
			{Major: dst, Provider: "azure", Method: Logical},
			{Major: dst, Provider: "azure", Method: BlueGreen},
			{Major: dst},
		} {
			c, b := azureView(t, 14, target, azureFacts(azureAll+" "+azureByPath))
			azureClear(t, c, b)
		}
		// These names alone cannot establish configuration or dependency facts.
		needsMore := "pg_failover_slots pg_stat_statements pgcrypto postgis"
		for _, name := range strings.Fields(needsMore) {
			c, b := azureView(t, 14, azureTarget(dst), azureFacts(name))
			if c.Status == Block || len(b.Blockers.Items) != 0 ||
				b.ExtensionPath.Items[0].Blocker {
				t.Errorf("14 to %d: %s alone invented a blocker: %+v", dst, name, c)
			}
		}
	}
	for _, names := range []string{
		"", "orafce pg_hint_plan", "PG_REPACK age_tools hypopg_extra pg_partman_bgw",
		"new_semver pgrouting_tools semver2 timescaledb_toolkit",
	} {
		c, b := azureView(t, 14, azureTarget(17), azureFacts(names))
		azureClear(t, c, b)
	}
	target := Target{Major: 19, Provider: "azure"}
	c, b := azureView(t, 18, target, azureFacts("pg_repack"))
	azureBlocked(t, c, b, 1, 1)
	target.Method = Logical
	f := azureFacts("pg_repack")
	f.available["pg_repack"] = []string{"2.7"}
	c, b = azureView(t, 18, target, f)
	if c.Status != Warn || c.Total != 1 || len(b.Blockers.Items) != 0 {
		t.Errorf("logical version change must still warn: %+v", c)
	}
	azureExample(t, c, b, "pg_repack", false)
}

func TestPG19AzureExtensionEvidence(t *testing.T) {
	t.Parallel()
	f := azureFacts("age hypopg pg_partman pg_repack vector")
	f.available["pg_partman"] = []string{"2.7", "2.8"}
	delete(f.available, "hypopg")
	c, b := azureView(t, 18, azureTarget(19), f)
	azureBlocked(t, c, b, 4, 4)
	for _, name := range []string{"age", "hypopg", "pg_partman", "pg_repack"} {
		azureExample(t, c, b, name, true)
	}
	if b.ExtensionPath.Items[4].Blocker {
		t.Error("the other blockers contaminated vector")
	}
	f = azureFacts("hypopg")
	c, known := azureView(t, 18, azureTarget(19), f)
	azureBlocked(t, c, known, 1, 1)
	for _, why := range []string{"no target_database was named", "peer runs 18, expected 19"} {
		f.available, f.availableWhy = nil, why
		c, b = azureView(t, 18, azureTarget(19), f)
		path, blocks := b.ExtensionPath, b.Blockers
		if (c.Status != Unknown && !(c.Status == Block && c.Incomplete)) ||
			!strings.Contains(c.Reason, why) || path.State != SectionUnknown ||
			!strings.Contains(path.Reason, why) ||
			!strings.Contains(stepIndex(t, b, "extension_path").Detail, why) ||
			blocks.State != SectionUnknown || !slices.Contains(blocks.Unknown, "U2") ||
			b.Hash == known.Hash || b.ExtensionPath.Items[0].TargetVersions != nil {
			t.Errorf("peer gap lost: %+v / %+v", c, path)
		}
		azureSaved(t, b, 1, 1)
		azureExample(t, c, b, "hypopg", true)
	}
	f.installedErr = errors.New("inventory interrupted")
	c, b = azureView(t, 18, azureTarget(19), f)
	if c.Status != Unknown || len(c.Rows) != 0 || c.Total != 0 ||
		len(b.ExtensionPath.Items) != 0 || b.ExtensionPath.State != SectionUnknown ||
		len(b.Blockers.Items) != 0 || !slices.Contains(b.Blockers.Unknown, "U2") {
		t.Errorf("discard interrupted source evidence: %+v / %+v", c, b.Blockers)
	}
	c, b = azureView(t, 18, azureTarget(19), azureFacts("hypopg"))
	azureBlocked(t, c, b, 1, 1)
	if b.Hash != known.Hash {
		t.Error("identical observations after recovery changed the stored brief")
	}
}

func TestPG19AzureExtensionSamples(t *testing.T) {
	t.Parallel()
	f := azureFacts("hypopg intarray isn ltree pg_stat_statements pg_trgm pgcrypto " +
		"postgis tablefunc uuid-ossp vector")
	delete(f.available, "vector")
	c, b := azureView(t, 18, azureTarget(19), f)
	azureBlocked(t, c, b, 2, 2)
	azureExample(t, c, b, "hypopg", true)
	azureExample(t, c, b, "vector", false)

	// Reverse the order. One header for hypopg must explain both issues.
	f = azureFacts("amcheck bloom btree_gin btree_gist citext cube dblink dict_int " +
		"earthdistance hstore hypopg")
	delete(f.available, "amcheck")
	f.available["hypopg"] = []string{"2.7"}
	c, b = azureView(t, 18, azureTarget(19), f)
	azureBlocked(t, c, b, 2, 2)
	azureExample(t, c, b, "amcheck", false)
	azureExample(t, c, b, "hypopg", true)

	for _, n := range []int{52, 1000, 1001} {
		for _, missingFirst := range []bool{false, true} {
			azureFullSample(t, n, missingFirst)
		}
	}
}

func azureFullSample(t *testing.T, n int, missingFirst bool) {
	t.Helper()
	f := azureFacts("")
	for i := 1; i <= min(n, 1000)-2; i++ {
		name := fmt.Sprintf("example_%04d", i)
		f.installed = append(f.installed, extension{name, "1.0"})
		if i > 50 {
			f.available[name] = []string{"1.0"}
		} else if !missingFirst {
			f.available[name] = []string{"2.7"}
		}
	}
	f.installed = append(f.installed, extension{"hypopg", "1.0"}, extension{"ltree", "1.0"})
	f.available["hypopg"] = []string{"1.0"}
	blockers := 2
	if missingFirst {
		f.available["ltree"] = []string{"2.8"}
		blockers = 51
	}
	if n > 1000 {
		// The overflow sentinel would block if accidentally treated as observed.
		f.installed = append(f.installed, extension{"timescaledb", "1.0"})
	}
	c, b := azureView(t, 18, azureTarget(19), f)
	azureBlocked(t, c, b, 52, blockers)
	azureExample(t, c, b, "hypopg", true)
	azureExample(t, c, b, "ltree", false)
	azureEarlyExample(t, b, missingFirst)
	if c.Incomplete != (n > 1000) {
		t.Errorf("n=%d: wrong completeness for 52 affected names: %s", n, c.Reason)
	}
	if n > 1000 {
		limitReason(t, "provider U2", c.Reason)
		limitReason(t, "provider path", b.ExtensionPath.Reason)
		if b.ExtensionPath.State != SectionUnknown || b.Blockers.State != SectionUnknown ||
			!slices.Contains(b.Blockers.Unknown, "U2") ||
			strings.Contains(fmt.Sprint(c.Rows, b.Blockers), "timescaledb") {
			t.Errorf("lost gap or counted row 1001: %+v", b.Blockers)
		}
	}
}

func azureEarlyExample(t *testing.T, b Brief, missing bool) {
	t.Helper()
	detail := stepIndex(t, b, "extension_path").Detail
	for i := 1; i <= 50; i++ {
		header := fmt.Sprintf("example_%04d 1.0: ", i)
		_, entry, shown := strings.Cut(detail, header)
		if !shown {
			continue
		}
		if next := azureHeader.FindStringIndex(entry); next != nil {
			entry = entry[:next[0]]
		}
		if (missing && azureAbsent.MatchString(entry)) ||
			(!missing && strings.Contains(entry, "2.7")) {
			return
		}
	}
	t.Errorf("lost every early example in the operator plan: %q", detail)
}

func azureView(t *testing.T, src int, target Target, f briefFacts) (Check, Brief) {
	t.Helper()
	target = target.Normalized()
	if err := target.Validate(src); err != nil {
		t.Fatalf("invalid fixture %d to %+v: %v", src, target, err)
	}
	observed := f
	observed.installed = slices.Clone(f.installed)
	in := input{src: source{major: src, versionNum: src * 10000},
		target: target, opts: Options{brief: &f}}
	c, err := checkExtensions(context.Background(), nil, in)
	if err != nil || f.installedErr != nil {
		if err == nil || !errors.Is(err, f.installedErr) {
			t.Fatalf("U2 read error %v, expected %v", err, f.installedErr)
		}
		c = unknownFrom(check{id: "U2"}, err)
	}
	r := limitReport(c)
	r.SourceMajor, r.SourceVersionNum = src, in.src.versionNum
	r.Database, r.Target = "example", target
	if f.available == nil && strings.HasPrefix(f.availableWhy, "no target_database") {
		r.TargetDatabase = ""
	}
	c, ok := r.Check("U2")
	if !ok {
		t.Fatal("the report is missing U2")
	}
	azureFinding(t, r, c)
	doc, err := json.Marshal(newBrief(r, f, BriefOptions{NewestOfferedMajor: target.Major}))
	if err != nil {
		t.Fatalf("encode the brief for storage: %v", err)
	}
	var b Brief
	if err := json.Unmarshal(doc, &b); err != nil {
		t.Fatalf("decode the saved brief: %v", err)
	}
	if len(b.Hash) != 64 || b.Hash != briefHash(b) {
		t.Fatal("the serialized plan lost its content hash")
	}
	azureInventory(t, b, observed)
	return c, b
}

func azureFinding(t *testing.T, r Report, c Check) {
	t.Helper()
	out := Findings(r)
	if c.Status == Pass {
		if len(out) != 0 {
			t.Errorf("clean extension check produced %d findings", len(out))
		}
		return
	}
	if len(out) != 1 || out[0].RecommendedSQL != "" {
		t.Fatalf("want one advisory U2 finding without SQL, got %d", len(out))
	}
	if r.Target.Provider == "azure" && r.Target.Method == PGUpgrade &&
		azureHazard.MatchString(fmt.Sprintln(c.Reason, c.Rows, out[0].Recommendation)) {
		t.Errorf("unsafe U2 advice for %d installed names", c.Total)
	}
	d := out[0].Detail
	want := "info"
	if c.Status == Block {
		want = "warning"
	}
	if out[0].Severity != want || d["check"] != "U2" || d["status"] != string(c.Status) ||
		d["total"] != c.Total || d["reason"] != c.Reason ||
		d["provider"] != r.Target.Provider ||
		(d["incomplete"] == true) != c.Incomplete {
		t.Errorf("invalid U2 finding for %d names, status %s", c.Total, c.Status)
	}
	rows, ok := d["rows"].([]any)
	if !ok || len(rows) != len(c.Rows) {
		t.Fatalf("finding has %d rows, want %d", len(rows), len(c.Rows))
	}
	for i, expected := range c.Rows {
		row, ok := rows[i].(map[string]any)
		for key, value := range expected {
			if !ok || row[key] != value {
				t.Fatalf("finding changed U2 row %d: %v vs %v", i, row, expected)
			}
		}
	}
}

var azureHeader = regexp.MustCompile("([a-zA-Z0-9_-]+) 1\\.0: ")

func azureInventory(t *testing.T, b Brief, f briefFacts) {
	t.Helper()
	count := min(1000, len(f.installed))
	if f.installedErr != nil {
		count = 0
	}
	if len(b.ExtensionPath.Items) != count {
		t.Fatalf("saved %d names, expected %d", len(b.ExtensionPath.Items), count)
	}
	for i, item := range b.ExtensionPath.Items {
		e := f.installed[i]
		if item.Extension != e.name || item.InstalledVersion != e.version ||
			!slices.Equal(item.TargetVersions, f.available[e.name]) {
			t.Fatalf("wrong inventory order or peer versions at %d: %+v", i, item)
		}
	}
	step := stepIndex(t, b, "extension_path")
	headers := azureHeader.FindAllStringSubmatch(step.Detail, -1)
	if step.Owner != "operator" || len(headers) != min(10, count) ||
		(count > 10 && !strings.Contains(step.Detail, fmt.Sprintf("%d more", count-10))) {
		t.Errorf("expected bounded extension checklist for %d: %q", count, step.Detail)
	}
	seen := map[string]bool{}
	for _, h := range headers {
		if seen[h[1]] {
			t.Errorf("duplicate operator entry for %s", h[1])
		}
		seen[h[1]] = true
	}
}

func azureClear(t *testing.T, c Check, b Brief) {
	t.Helper()
	if c.Status != Pass || c.Incomplete || c.Total != 0 || len(c.Rows) != 0 ||
		len(b.Blockers.Items) != 0 || b.Blockers.Summary != NoBlockersFound ||
		b.ExtensionPath.State != SectionKnown {
		t.Errorf("%s %s %d to %d: false problem for %v: %+v", b.Provider, b.Method,
			b.Source.Major, b.Target.Major, b.ExtensionPath.Items, c)
	}
	for _, item := range b.ExtensionPath.Items {
		if item.Blocker || (b.Provider != "azure" && azureWord.MatchString(item.Path)) {
			t.Errorf("wrong advice for %s %s: %+v", b.Provider, b.Method, item)
		}
	}
}

var azureWord = regexp.MustCompile("(?i)\\bazure\\b")
var azureHazard = regexp.MustCompile("(?i)\\b(drop|alter|create)\\s+extension\\b|" +
	"\\b(no (user |persistent )?data|data[- ]free|stateless|non[- ]persistent)\\b|" +
	"(^|[.:;]\\s*|\\b(must|should|then|or)\\s+)(drop|remove)\\b")

func azureBlocked(t *testing.T, c Check, b Brief, total, blockers int) {
	t.Helper()
	if c.Status != Block || c.Total != total || len(c.Rows) != min(total, 50) ||
		(c.Incomplete && len(b.ExtensionPath.Items) < 1000) ||
		!azureWord.MatchString(fmt.Sprint(c.Reason, " ", c.Rows)) {
		t.Errorf("%d to %d: expected %d affected names and an Azure block, got %s %d: %s",
			b.Source.Major, b.Target.Major, total, c.Status, c.Total, c.Reason)
	}
	seen := map[string]bool{}
	for _, row := range c.Rows {
		name := row["extension"]
		if name == "" || seen[name] || row["installed_version"] != "1.0" {
			t.Errorf("invalid or duplicate U2 example: %v", row)
		}
		seen[name] = true
	}
	if !c.Incomplete && (b.ExtensionPath.State != SectionKnown ||
		b.Blockers.State != SectionKnown || len(b.Blockers.Unknown) != 0) {
		t.Error("confirmed provider rule discarded known peer evidence")
	}
	azureSaved(t, b, total, blockers)
}

func azureSaved(t *testing.T, b Brief, total, blockers int) {
	t.Helper()
	resolve := stepIndex(t, b, "resolve_blockers")
	if resolve.Owner != "operator" || !strings.Contains(resolve.Detail, "U2") ||
		strings.Contains(resolve.Detail, NoBlockersFound) || b.Blockers.Summary == "" ||
		strings.Contains(b.Blockers.Summary, NoBlockersFound) {
		t.Errorf("operator lost U2: %s / %s", resolve.Detail, b.Blockers.Summary)
	}
	sum, confirmed := 0, 0
	for _, bl := range b.Blockers.Items {
		if bl.Check != "U2" || bl.Total < 1 || azureHazard.MatchString(bl.Reason) ||
			azureHazard.MatchString(bl.Title) {
			t.Errorf("invalid or unsafe saved blocker: %+v", bl)
		}
		sum += bl.Total
	}
	for _, item := range b.ExtensionPath.Items {
		if item.Blocker {
			confirmed++
		}
		if azureHazard.MatchString(item.Path) {
			t.Errorf("unsafe operator path for %s: %s", item.Extension, item.Path)
		}
	}
	// One grouped check can include peer warnings in Total. Do not count a name twice.
	if confirmed != blockers || sum < blockers || sum > total ||
		!azureWord.MatchString(fmt.Sprint(b.Blockers.Items)) {
		t.Errorf("expected %d blocked names among %d: %+v", blockers, total, b.Blockers)
	}
	for _, s := range []string{resolve.Detail, stepIndex(t, b, "extension_path").Detail} {
		if azureHazard.MatchString(s) {
			t.Errorf("unsafe operator instructions: %q", s)
		}
	}
}

var azureAbsent = regexp.MustCompile("(?i)\\b(missing|absent|unavailable|lacks?|" +
	"not (available|offered|present|provided|installed|found)|" +
	"(does not|doesn't) (offer|have|provide|include)|no (versions?|offer))\\b")

func azureExample(t *testing.T, c Check, b Brief, name string, provider bool) {
	t.Helper()
	i := slices.IndexFunc(c.Rows, func(r Row) bool { return r["extension"] == name })
	j := slices.IndexFunc(b.ExtensionPath.Items, func(s ExtensionStep) bool {
		return s.Extension == name
	})
	detail := stepIndex(t, b, "extension_path").Detail
	_, entry, ok := strings.Cut(detail, name+" 1.0: ")
	if i < 0 || j < 0 || !ok {
		t.Errorf("%d to %d: lost %s in U2, brief or checklist: %s",
			b.Source.Major, b.Target.Major, name, detail)
		return
	}
	if next := azureHeader.FindStringIndex(entry); next != nil {
		entry = entry[:next[0]]
	}
	item := b.ExtensionPath.Items[j]
	target := c.Rows[i]["target"]
	unknown := b.ExtensionPath.State == SectionUnknown && item.TargetVersions == nil
	missing := !unknown && len(item.TargetVersions) == 0
	if item.Blocker != (provider || missing) {
		t.Errorf("wrong blocker status for %s: %+v", name, item)
	}
	if azureAbsent.MatchString(target) != missing {
		t.Errorf("%s has misleading peer evidence in U2: %q", name, target)
	}
	for _, text := range []string{item.Path, entry} {
		if (provider && !azureWord.MatchString(text)) ||
			(provider && strings.HasPrefix(strings.ToLower(text), "carried")) {
			t.Errorf("wrong provider advice for %s: %q", name, text)
		}
		if (unknown || missing) && azureAbsent.MatchString(text) != missing {
			t.Errorf("unknown and absent peer confused for %s: %q", name, text)
		}
		if len(item.TargetVersions) > 0 && !slices.Contains(item.TargetVersions, "1.0") {
			v := item.TargetVersions[0]
			if !strings.Contains(text, v) || !strings.Contains(target, v) {
				t.Errorf("%s lost peer %s: %s / %s", name, v, target, text)
			}
		}
	}
}
