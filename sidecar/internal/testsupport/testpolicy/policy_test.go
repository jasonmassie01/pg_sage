package testpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The parser reads isolated source, never a live process. A file-level
// budget may shrink, but cannot excuse a different source or a new read.
func TestReadTargets(t *testing.T) {
	src := `package p
import ("os"; "path/filepath")
const guide="../docs/quickstart.md"
func f(){
 os.ReadFile(guide)
 os.ReadFile(filepath.Join("..","config.go"))
 os.ReadFile("ci.yml")
 os.ReadFile("ci.yml")
 os.ReadFile("response.json")
 os.ReadFile("example.yaml")
 os.ReadFile("notes.md.bak")
}`
	got, err := targets("foo_test.go", []byte(src))
	if err != nil || len(got) != 4 || got["quickstart.md"] != 1 || got["config.go"] != 1 ||
		got["ci.yml"] != 2 || got["example.yaml"] != 1 {
		t.Fatalf("reads %v: %v", got, err)
	}
	if _, err := targets("invalid_test.go", []byte("broken")); err == nil {
		t.Fatal("invalid Go accepted")
	}
}

func TestPolicyRejectsNewFilesAndExtraReads(t *testing.T) {
	known := "internal/p/observation_coverage_test.go"
	for _, tc := range []struct {
		file, src string
		want      string
	}{
		{known, "package p", ""},
		{"new_coverage_test.go", "package p", "behavior in the filename"},
		{"named_test.go", `package p;func f(){os.ReadFile("ci.yml")}`, "ci.yml"},
		{known, `package p;func f(){os.ReadFile("ci.yml");os.ReadFile("ci.yml")}`, "ci.yml"},
		{known, `package p;func f(){os.ReadFile("ci.yml")}`, ""},
	} {
		limits := allowance{known: {"-": 1, "ci.yml": 1}}
		errors := limits.problems(tc.file, []byte(tc.src))
		if (tc.want == "") != (len(errors) == 0) || !strings.Contains(strings.Join(errors, " "), tc.want) {
			t.Errorf("%s %q got %v", tc.file, tc.want, errors)
		}
	}
}

func TestReadPolicy(t *testing.T) {
	for _, bad := range []string{"file\tci.yml\t1\t", "file\tci.yml\t0\twhy", "bad",
		"file\tci.yml\t2\twhy\nfile\tci.yml\t1\twhy", "foo_boost_test.go\t-\t1\told",
		"internal/coverage_test.go\t-\t2\told"} {
		if _, err := parseLedger(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRepository(t *testing.T) {
	root := filepath.Clean("../../..")
	var ledger string
	for _, name := range []string{".source-tests", ".test-names"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		ledger += string(data) + "\n"
	}
	rules, err := parseLedger(ledger)
	if err != nil {
		t.Fatal(err)
	}
	problems, err := rules.review(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}
