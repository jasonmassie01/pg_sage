package agentposture

import (
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/urgency"
	"time"
)

// AnalyzerFinding is f as a sage.findings row. It never carries
// RecommendedSQL or RollbackSQL: the analyzer turns only findings with
// RecommendedSQL into recommendations and the executor acts only on
// those, so a posture finding stays a manual script (L1, G0-05). The fix
// is kept in the detail as manual_script.
func (f Finding) AnalyzerFinding() analyzer.Finding {
	detail := map[string]any{
		"detector":       f.Detector,
		"section":        Section,
		"proposal_level": ProposalLevel,
	}
	for key, v := range map[string]string{"detail": f.Detail, "manual_script": f.FixScript,
		"caveat": f.Caveat} {
		if v != "" {
			detail[key] = v
		}
	}
	if len(f.Evidence) > 0 {
		detail["evidence"] = f.Evidence
	}
	if f.DataAPIExposed != "" {
		detail["data_api_exposed"] = f.DataAPIExposed
	}
	exposureDetail(f.Detector, detail)
	f.addPriority(detail)
	return analyzer.Finding{
		Category:         f.Category(),
		Severity:         string(f.Severity),
		ObjectType:       f.ObjectType,
		ObjectIdentifier: f.Object,
		Title:            f.Title,
		Detail:           detail,
		Recommendation:   f.Recommendation,
		RuleID:           f.Detector,
	}
}

func (f Finding) addPriority(d map[string]any) {
	s := f.priority
	if f.Detector == "AP-03" && f.anonymousRead &&
		(f.DataAPIExposed == DataAPIExposed || f.DataAPIExposed == DataAPINotExposed) {
		s.Fact = urgency.Exposed{ToStrangers: f.DataAPIExposed == DataAPIExposed}
	}
	if s.Fact == nil {
		return
	}
	level, by, horizon, why := urgency.Of(s)
	if level == urgency.None {
		return
	}
	d["urgency"], d["why"] = string(level), why
	if by != nil {
		d["due_at"] = by.UTC().Format(time.RFC3339)
	}
	if horizon != "" {
		d["horizon"] = horizon
	}
}
