package analyzer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/planhash"
)

// planPair holds current and previous EXPLAIN plans for comparison.
type planPair struct {
	QueryID      int64
	QueryText    string
	CurrentPlan  []byte
	CurrentCost  float64
	CurrentTime  float64
	PreviousPlan []byte
	PreviousCost float64
	PreviousTime float64
	// CurrentAt and PreviousAt are the two plans' capture times.
	CurrentAt, PreviousAt time.Time
	// Roots resolves both plans' partitions; nil hashes them unresolved.
	Roots planhash.RootResolver
}

// planDiffResult captures the delta between two plans.
type planDiffResult struct {
	current, previous planFacts
	CostRatio         float64
	NodeChanges       []string
	NewDiskSpills     bool
}

// nodeEntry is a flattened plan tree node with depth.
type nodeEntry struct {
	Depth    int
	NodeType string
}

// rulePlanRegression iterates plan pairs and emits findings for
// regressions detected by diffPlans.
func rulePlanRegression(pairs []planPair) []Finding {
	var findings []Finding
	for _, p := range pairs {
		if f := planAdvice(p); f != nil {
			findings = append(findings, *f)
		}
	}
	return findings
}

// regressionOf is the pair's plan_regression finding, or nil.
func regressionOf(p planPair) *Finding {
	if !mayRegress(p) || p.PreviousCost <= 0 || p.CurrentCost < 1 ||
		p.CurrentCost/p.PreviousCost < 1.5 {
		return nil
	}
	r := diffPlans(p)
	if len(r.current.nodes) == 0 && len(r.previous.nodes) == 0 {
		return nil
	}
	sev := severityFromCostRatio(r.CostRatio)
	if sev == "info" {
		if len(r.NodeChanges) == 0 && !r.NewDiskSpills {
			return nil
		}
		sev = "warning"
	}
	f := planFinding(p, r, sev)
	f.Title = fmt.Sprintf("Estimated plan cost rose %.1fx for query %d", r.CostRatio, p.QueryID)
	f.Recommendation = "Compare execution times with matching parameters before changing the plan."
	if _, ok := f.Detail["plan_changed"]; !ok {
		// A partial pair can support a standalone cost estimate only.
		if r.CostRatio < 2 {
			return nil
		}
		delete(f.Detail, "new_disk_spills")
		delete(f.Detail, "node_changes")
		f.Recommendation = "The plans cannot be compared. Capture both again with execution times."
	}
	return f
}

func planFinding(p planPair, r *planDiffResult, sev string) *Finding {
	f := &Finding{
		Category:         "plan_regression",
		Severity:         sev,
		ObjectType:       "query",
		ObjectIdentifier: fmt.Sprintf("queryid:%d", p.QueryID),
		Detail: map[string]any{
			"queryid":          p.QueryID,
			"query":            p.QueryText,
			"cost_ratio":       r.CostRatio,
			"previous_cost":    p.PreviousCost,
			"current_cost":     p.CurrentCost,
			"node_changes":     r.NodeChanges,
			"new_disk_spills":  r.NewDiskSpills,
			"previous_summary": r.previous.summary(),
			"current_summary":  r.current.summary(),
		},
	}
	addPlanHashes(f.Detail, p)
	if len(r.previous.nodes) == 0 || len(r.current.nodes) == 0 {
		delete(f.Detail, "plan_changed")
	}
	return f
}

// addPlanHashes records both plan fingerprints (internal/planhash).
// plan_changed is set only when both plans could be fingerprinted with
// the same version (resolved v2 or unresolved v2u), so an unreadable or
// incomparable plan is never reported as "changed" or "unchanged".
func addPlanHashes(detail map[string]any, p planPair) {
	opts := planhash.Options{Roots: p.Roots}
	cur, curErr := planhash.ComputeWith(p.CurrentPlan, opts)
	prev, prevErr := planhash.ComputeWith(p.PreviousPlan, opts)
	if curErr == nil {
		detail["current_plan_hash"] = cur
	}
	if prevErr == nil {
		detail["previous_plan_hash"] = prev
	}
	if curErr == nil && prevErr == nil && hashVersion(cur) == hashVersion(prev) {
		detail["plan_changed"] = cur != prev
	}
}

func hashVersion(hash string) string {
	version, _, _ := strings.Cut(hash, ":")
	return version
}

// diffPlans decodes each plan once for both timed and estimated findings.
// Fingerprints still use the independent versioned planhash implementation.
func diffPlans(p planPair) *planDiffResult {
	now, before := inspectPlan(p.CurrentPlan), inspectPlan(p.PreviousPlan)
	r := &planDiffResult{current: now, previous: before}
	if p.PreviousCost > 0 {
		r.CostRatio = p.CurrentCost / p.PreviousCost
	}
	if len(now.nodes) > 0 && len(before.nodes) > 0 {
		r.NodeChanges = detectNodeChanges(now.nodes, before.nodes)
		r.NewDiskSpills = len(now.spills) > 0 && len(before.spills) == 0
	}
	return r
}

// detectNodeChanges compares current and previous node lists and
// returns human-readable descriptions of structural downgrades.
func detectNodeChanges(
	current, previous []nodeEntry,
) []string {
	prevSet := make(map[string]int)
	for _, e := range previous {
		prevSet[e.NodeType]++
	}
	curSet := make(map[string]int)
	for _, e := range current {
		curSet[e.NodeType]++
	}
	var changes []string
	type downgrade struct{ worse, better string }
	downgrades := []downgrade{
		{"Seq Scan", "Index Scan"},
		{"Seq Scan", "Index Only Scan"},
		{"Hash Join", "Nested Loop"},
		{"Sort", "Index Scan"},
		{"Bitmap Heap Scan", "Index Scan"},
	}
	for _, d := range downgrades {
		if curSet[d.worse] > prevSet[d.worse] &&
			curSet[d.better] < prevSet[d.better] {
			changes = append(changes, d.better+" \u2192 "+d.worse)
		}
	}
	if curSet["Seq Scan"] > prevSet["Seq Scan"] {
		for _, prev := range previous {
			name := prev.NodeType
			if strings.Contains(name, "Index") && curSet[name] == 0 && !containsChange(changes, name) {
				changes = append(changes, name+" → Seq Scan")
			}
		}
	}
	return changes
}

func containsChange(changes []string, nodeType string) bool {
	for _, c := range changes {
		if strings.Contains(c, nodeType) {
			return true
		}
	}
	return false
}

// planNodeFull includes all fields needed for spill detection.
type planNodeFull struct {
	NodeType      string         `json:"Node Type"`
	Schema        string         `json:"Schema"`
	Alias         string         `json:"Alias"`
	HeapFetches   executionCount `json:"Heap Fetches"`
	Planned       executionCount `json:"Workers Planned"`
	Launched      executionCount `json:"Workers Launched"`
	RelationName  string         `json:"Relation Name"`
	IndexName     string         `json:"Index Name"`
	Expected      float64        `json:"Plan Rows"`
	Rows          float64        `json:"Actual Rows"`
	Loops         float64        `json:"Actual Loops"`
	SortSpaceType string         `json:"Sort Space Type"`
	HashBatches   int            `json:"Hash Batches"`
	Plans         []planNodeFull `json:"Plans"`
}

// The summary follows only the first child. Structural comparisons and spill
// advice include every branch, in the order PostgreSQL reported it.
type planFacts struct {
	root   planNodeFull
	nodes  []nodeEntry
	path   []string
	spills []string
}

func inspectPlan(raw []byte) planFacts {
	var plans []struct{ Plan planNodeFull }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return planFacts{}
	}
	facts := planFacts{root: plans[0].Plan}
	if !facts.visit(&facts.root, 0, true) {
		return planFacts{}
	}
	return facts
}

func (p *planFacts) visit(n *planNodeFull, depth int, onPath bool) bool {
	if n.NodeType == "" {
		return false
	}
	p.nodes = append(p.nodes, nodeEntry{depth, n.NodeType})
	diskSort := n.NodeType == "Sort" && n.SortSpaceType == "Disk"
	if diskSort || (strings.Contains(n.NodeType, "Hash") && n.HashBatches > 1) {
		p.spills = append(p.spills, n.NodeType)
	}
	if onPath {
		label := n.NodeType
		if diskSort {
			label += " (Disk)"
		}
		p.path = append(p.path, label)
	}
	for i := range n.Plans {
		if !p.visit(&n.Plans[i], depth+1, onPath && i == 0) {
			return false
		}
	}
	return true
}

func (p *planFacts) summary() string {
	return strings.Join(p.path, " → ")
}

// severityFromCostRatio maps a cost ratio to a severity level.
func severityFromCostRatio(ratio float64) string {
	if ratio >= 10.0 {
		return "critical"
	}
	if ratio >= 2.0 {
		return "warning"
	}
	return "info"
}
