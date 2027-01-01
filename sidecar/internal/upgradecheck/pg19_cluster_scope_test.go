package upgradecheck

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Exercise the public JSON contract independently of the implementation types.
// The live fixtures cover concurrent reads, catalog boundaries and cancellation.
type clusterWire struct {
	Status     Status       `json:"status"`
	Incomplete bool         `json:"incomplete"`
	Reason     string       `json:"reason"`
	Required   *int         `json:"databases_required"`
	Checked    int          `json:"databases_checked_for_routines"`
	Defaults   bool         `json:"defaults_complete"`
	Total      int          `json:"total"`
	Rows       []clusterHit `json:"rows"`
}

type clusterHit struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

const clusterKey = "cluster_settings"

func clusterJSON(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func readClusterWire(t *testing.T, v any) clusterWire {
	t.Helper()
	var view struct {
		Cluster json.RawMessage `json:"cluster_settings"`
	}
	if err := json.Unmarshal(clusterJSON(t, v), &view); err != nil || len(view.Cluster) == 0 {
		t.Fatalf("%T lacks cluster_settings, decode error %v", v, err)
	}
	var c clusterWire
	if err := json.Unmarshal(view.Cluster, &c); err != nil {
		t.Fatalf("invalid cluster settings: %v", err)
	}
	var got, want map[string]any
	if json.Unmarshal(view.Cluster, &got) != nil || json.Unmarshal(clusterJSON(t, c), &want) != nil ||
		!reflect.DeepEqual(got, want) || c.Reason == "" || c.Rows == nil {
		t.Fatalf("incomplete or unexpected cluster fields: %s", view.Cluster)
	}
	return c
}

func withCluster(t *testing.T, c clusterWire, local Check) Brief {
	t.Helper()
	doc := clusterJSON(t, struct {
		Report
		Cluster clusterWire `json:"cluster_settings"`
	}{truthReport(local, PGUpgrade), c})
	var rep Report
	if err := json.Unmarshal(doc, &rep); err != nil {
		t.Fatal(err)
	}
	return newBrief(rep, briefFacts{}, BriefOptions{})
}

func TestPG19ClusterScopePartialSummary(t *testing.T) {
	t.Parallel()
	required := 4
	c := clusterWire{Status: Block, Incomplete: true, Required: &required,
		Checked: 1, Defaults: true, Reason: "Check every database before the upgrade.",
		Total: 51, Rows: []clusterHit{{"escape_string_warning", 51}}}
	b := withCluster(t, c, Check{ID: "U6", Status: Block, Total: 1, Reason: "Local risk."})
	requireHonestBrief(t, b, 2)
	if !slices.Contains(b.Blockers.Unknown, clusterKey) || !hasCheckBlocker(b, clusterKey) ||
		!hasCheckBlocker(b, "U6") || !strings.Contains(b.Checklist[0].Detail, c.Reason) ||
		!reflect.DeepEqual(readClusterWire(t, b), c) {
		t.Fatalf("lost sibling evidence alongside a local blocker: %+v", b.Blockers)
	}
	c.Rows[0].Count, c.Total = 50, 50
	next := withCluster(t, c, Check{ID: "U6", Status: Block, Total: 1, Reason: "Local risk."})
	if b.Hash == "" || b.Hash == next.Hash || next.Blockers.Items[1].Total != 50 {
		t.Fatalf("changing a grouped count did not change the brief: %+v", next.Blockers)
	}
}

func TestPG19ClusterScopeMissingEvidence(t *testing.T) {
	t.Parallel()
	one, zero := 1, 0
	clean := clusterWire{Status: Pass, Required: &one, Checked: 1, Defaults: true,
		Rows: []clusterHit{}, Reason: "Only this database needed a routine check."}
	complete := withCluster(t, clean, Check{})
	if complete.Blockers.State != SectionKnown || len(complete.Blockers.Items) != 0 ||
		len(complete.Blockers.Unknown) != 0 || !reflect.DeepEqual(readClusterWire(t, complete), clean) {
		t.Fatal("a fully observed clean settings check must remain clear")
	}
	for _, change := range []func(*clusterWire){
		func(c *clusterWire) { c.Required = nil },
		func(c *clusterWire) { c.Required = &zero },
		func(c *clusterWire) { c.Checked = 0 },
		func(c *clusterWire) { c.Checked = 2 },
		func(c *clusterWire) { c.Defaults = false },
		func(c *clusterWire) { c.Incomplete = true },
		func(c *clusterWire) { c.Status = Unknown },
		func(c *clusterWire) { c.Status = "unrecognized" },
		func(c *clusterWire) { c.Total = -1 },
	} {
		c := clean
		change(&c)
		b := withCluster(t, c, Check{})
		requireHonestBrief(t, b, 0)
		if !slices.Contains(b.Blockers.Unknown, clusterKey) || b.Hash == complete.Hash {
			t.Errorf("invalid cluster coverage cleared the brief: %+v", c)
		}
	}
}
