package producercontract

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// No shared state. Separate sources exercise every build variant and parser errors.
func TestProducerScanner(t *testing.T) {
	dir := t.TempDir()
	src := `//go:build unusual

package sample
var initSite = F{RecommendedSQL:"SQL"}
func (p *Store) change(){
	// f.RecommendedSQL="ignored"
	f.RecommendedSQL,f.Err = build()
	f.RecommendedSQL, f.Inverse = "", ""
	_ = func(){ f.RecommendedSQL="second" }
	p.Propose(x)
	p.ProposeWithMetadata(Proposal{SQL: stmt})
	p.SubmitCustodianProposalDecision(req)
}`
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("sites.go", src)
	write("ignore_test.go", "malformed test")
	got, err := scanSources(dir)
	want := []string{"sites.go#Store.change:call.Propose:1",
		"sites.go#Store.change:call.ProposeWithMetadata:1",
		"sites.go#Store.change:call.SubmitCustodianProposalDecision:1",
		"sites.go#Store.change:clear.RecommendedSQL:1",
		"sites.go#Store.change:write.Proposal.SQL:1",
		"sites.go#Store.change:write.RecommendedSQL:1",
		"sites.go#Store.change:write.RecommendedSQL:2",
		"sites.go#package:write.RecommendedSQL:1"}
	if err != nil || !reflect.DeepEqual(differences(got, nil), want) {
		t.Fatalf("sites=%v err=%v", got, err)
	}
	write("broken.go", "not go")
	if _, err := scanSources(dir); err == nil {
		t.Fatal("ignored malformed production source")
	}
}

func TestProducerInventoryRejectsUnclassifiedOrDuplicateSites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rows.tsv")
	for _, s := range []string{"a\tunknown", "a\tforward\na\tproduce", "a:call.Propose:1\tproduce",
		"a:clear.ForwardSQL:1\tsubmit", "a\t", "\tforward"} {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readInventory(path); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestProducerInventorySameCountDrift(t *testing.T) {
	actual := map[string]string{"new": "write.RecommendedSQL", "shared": "write.RecommendedSQL"}
	expected := map[string]string{"old": "produce", "shared": "forward"}
	if got := differences(actual, expected); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatalf("missed new producer: %v", got)
	}
	if got := differences(expected, actual); !reflect.DeepEqual(got, []string{"old"}) {
		t.Fatalf("missed stale entry: %v", got)
	}
}
