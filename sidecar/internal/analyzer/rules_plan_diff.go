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
	CostRatio     float64
	NodeChanges   []string
	NewDiskSpills bool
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
	if !mayRegress(p) {
		return nil
	}
	result := diffPlans(p.CurrentPlan, p.PreviousPlan, p.CurrentCost, p.PreviousCost)
	if result == nil {
		return nil
	}
	return buildPlanRegressionFinding(p, result)
}

// buildPlanRegressionFinding constructs a Finding from a detected
// plan regression.
func buildPlanRegressionFinding(
	p planPair, r *planDiffResult,
) *Finding {
	sev := severityFromCostRatio(r.CostRatio)
	if sev == "info" && (len(r.NodeChanges) > 0 || r.NewDiskSpills) {
		sev = "warning"
	}
	if sev == "info" {
		return nil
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
			"previous_summary": buildPlanSummary(p.PreviousPlan),
			"current_summary":  buildPlanSummary(p.CurrentPlan),
		},
	}
	addPlanHashes(f.Detail, p)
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

// diffPlans compares two EXPLAIN plans and returns a result when a
// regression is detected. Returns nil for trivial or improved plans.
func diffPlans(
	current, previous []byte,
	currentCost, previousCost float64,
) *planDiffResult {
	if currentCost < 1.0 && previousCost < 1.0 {
		return nil
	}
	if previousCost <= 0 {
		return nil
	}
	ratio := currentCost / previousCost
	if ratio < 1.0 {
		return nil
	}
	curNodes := collectNodeTypes(current)
	prevNodes := collectNodeTypes(previous)
	if curNodes == nil && prevNodes == nil {
		return nil
	}
	changes := detectNodeChanges(curNodes, prevNodes)
	newSpills := hasDiskSpill(current) && !hasDiskSpill(previous)

	if ratio >= 2.0 {
		return &planDiffResult{ratio, changes, newSpills}
	}
	if ratio >= 1.5 && (len(changes) > 0 || newSpills) {
		return &planDiffResult{ratio, changes, newSpills}
	}
	return nil
}

// collectNodeTypes walks the plan JSON tree and returns a flat list
// of (depth, nodeType) entries in pre-order.
func collectNodeTypes(planJSON []byte) []nodeEntry {
	root, ok := parsePlanRoot(planJSON)
	if !ok {
		return nil
	}
	var entries []nodeEntry
	walkNodes(root, 0, &entries)
	return entries
}

func walkNodes(node planNode, depth int, out *[]nodeEntry) {
	*out = append(*out, nodeEntry{Depth: depth, NodeType: node.NodeType})
	for _, child := range node.Plans {
		walkNodes(child, depth+1, out)
	}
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
			if strings.Contains(prev.NodeType, "Index") {
				found := false
				for _, cur := range current {
					if cur.NodeType == prev.NodeType {
						found = true
						break
					}
				}
				if !found &&
					!containsChange(changes, prev.NodeType) {
					changes = append(
						changes,
						prev.NodeType+" \u2192 Seq Scan",
					)
				}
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
	RelationName  string         `json:"Relation Name"`
	IndexName     string         `json:"Index Name"`
	Expected      float64        `json:"Plan Rows"`
	Rows          float64        `json:"Actual Rows"`
	Loops         float64        `json:"Actual Loops"`
	SortSpaceType string         `json:"Sort Space Type"`
	HashBatches   int            `json:"Hash Batches"`
	Plans         []planNodeFull `json:"Plans"`
}

// hasDiskSpill returns true if the plan contains a Sort with disk
// spill or a Hash with batches > 1.
func hasDiskSpill(planJSON []byte) bool {
	var wrapper []struct {
		Plan planNodeFull `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &wrapper); err != nil {
		return false
	}
	if len(wrapper) == 0 {
		return false
	}
	return walkForSpill(wrapper[0].Plan)
}

func walkForSpill(node planNodeFull) bool {
	if node.NodeType == "Sort" && node.SortSpaceType == "Disk" {
		return true
	}
	if strings.Contains(node.NodeType, "Hash") &&
		node.HashBatches > 1 {
		return true
	}
	for _, child := range node.Plans {
		if walkForSpill(child) {
			return true
		}
	}
	return false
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

// buildPlanSummary produces a compact one-line summary of a plan
// like "Seq Scan → Sort (Disk) → Limit".
func buildPlanSummary(planJSON []byte) string {
	root, ok := parsePlanRoot(planJSON)
	if !ok {
		return ""
	}
	var parts []string
	collectSummaryChain(root, planJSON, &parts)
	return strings.Join(parts, " \u2192 ")
}

func collectSummaryChain(
	node planNode, rawJSON []byte, parts *[]string,
) {
	label := node.NodeType
	if hasDiskSpillForNode(node.NodeType, rawJSON) {
		label += " (Disk)"
	}
	*parts = append(*parts, label)
	if len(node.Plans) > 0 {
		collectSummaryChain(node.Plans[0], rawJSON, parts)
	}
}

// hasDiskSpillForNode is a helper that checks if a specific Sort
// node in the raw JSON has Disk spill. This is a rough heuristic
// checking the raw JSON.
func hasDiskSpillForNode(nodeType string, rawJSON []byte) bool {
	if nodeType != "Sort" {
		return false
	}
	var wrapper []struct {
		Plan planNodeFull `json:"Plan"`
	}
	if err := json.Unmarshal(rawJSON, &wrapper); err != nil {
		return false
	}
	if len(wrapper) == 0 {
		return false
	}
	return findSortDisk(wrapper[0].Plan)
}

func findSortDisk(node planNodeFull) bool {
	if node.NodeType == "Sort" && node.SortSpaceType == "Disk" {
		return true
	}
	for _, child := range node.Plans {
		if findSortDisk(child) {
			return true
		}
	}
	return false
}
