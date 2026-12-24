package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func putFixture(t *testing.T, dir, file, body string) string {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A real package and test-only caller distinguish production use from unreferenced code.
// There is no database connection. The inventory parses literal SQL.
func TestInventoryRejectsTestOnlyReferencesAndAcceptsExistingDebt(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	putFixture(t, d, "go.mod", "module example.com/app\n\ngo 1.26.0\n")
	putFixture(t, d, "lib.go", `package app
type Reader interface { Read() }
type worker struct{}
func (*worker) Read() {}
func Live() { _ = "SELECT * FROM sage.rows" }
func Draft() {}
func run(){ Live() }
`)
	putFixture(t, d, "fixture_test.go", "package app\nfunc onlyTest(){ Draft() }\n")
	putFixture(t, d, ".deadcode-allow", "# no exceptions\n")
	err := run(d, "", false, false, "")
	if err == nil || !strings.Contains(err.Error(), "2 unresolved") {
		t.Fatalf("graph: %v", err)
	}
	prior := putFixture(t, d, "base.json", `{"func example.com/app.Draft":"one"}`)
	putFixture(t, d, ".deadcode-allow", "type example.com/app.Reader\tpublic interface\n")
	if err = run(d, "", false, false, prior); err != nil {
		t.Fatalf("existing exceptions: %v", err)
	}
	putFixture(t, d, "base.json", "{")
	if err = compare(d, nil, false, prior); err == nil {
		t.Fatal("partial base accepted")
	}
	putFixture(t, d, "lib.go", "package app\nfunc Broken(){ missing() }\n")
	if err = run(d, "", true, false, ""); err == nil || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("incomplete graph admitted: %v", err)
	}
}

func TestBinaryReportHasLocationsAndRejectsMissingNames(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	found := map[string]string{}
	const entry = `[{"Path":"app","Funcs":[{"Name":"Never","Position":{"File":"p.go","Line":4}}]}]`
	report := putFixture(t, d, "report.json", entry)
	if err := includeDeadcode(found, report); err != nil || found["binary app.Never"] != "p.go:4" {
		t.Fatalf("missing source: %v %v", found, err)
	}
	for _, bad := range []string{"", `[{}]`, `[{"Path":"app","Funcs":[{}]}]`} {
		putFixture(t, d, "report.json", bad)
		if err := includeDeadcode(found, report); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBinaryInventorySeparatesSharedFixtures(t *testing.T) {
	t.Parallel()
	const report = `[
        {"Path":"github.com/pg-sage/sidecar/internal/testsupport/check","Funcs":[{"Name":"Check"}]},
        {"Path":"github.com/pg-sage/sidecar/internal/testsupporting","Funcs":[{"Name":"Missing"}]},
        {"Path":"github.com/pg-sage/sidecar/internal/core","Funcs":[{"Name":"Real"}]}
    ]`
	found := map[string]string{}
	if err := includeDeadcode(found, putFixture(t, t.TempDir(), "inventory.json", report)); err != nil {
		t.Fatal(err)
	}
	const prefix = "binary github.com/pg-sage/sidecar/internal/"
	if len(found) != 2 || found[prefix+"core.Real"] == "" || found[prefix+"testsupporting.Missing"] == "" {
		t.Fatalf("incorrect production findings: %v", found)
	}
}
