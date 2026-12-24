package policy

// AreaRequirement applies to one current check-up area. Baseline evidence
// must be positive, never inferred from a missing check or a percent score.
type AreaRequirement struct {
	Area        string `json:"area" yaml:"area"`
	WithinHours int    `json:"within_hours" yaml:"within_hours"`
}

var oldArea = map[string]string{
	"recoverability": "backups", "capacity_cost": "space", "workload_stability": "speed",
	"security_access": "safety", "schema": "tables", "change_safety": "tables",
	"configuration": "postgres", "lifecycle": "postgres",
}

func (req SetRequirements) AreasMet(states map[string]string) bool {
	for _, r := range req.Areas {
		if states[r.Area] != "good" {
			return false
		}
	}
	for _, g := range req.Grades {
		if g.MinLetter == "F" {
			continue
		}
		id, ok := oldArea[g.Dimension]
		if !ok || states[id] != "good" {
			return false
		}
	}
	return true
}

func validateAreas(rows []AreaRequirement) error {
	seen := map[string]bool{}
	for _, row := range rows {
		switch row.Area {
		case "backups", "space", "speed", "safety", "tables", "postgres":
		default:
			return invalidSet("unknown check-up area %q", row.Area)
		}
		if seen[row.Area] || row.WithinHours < 1 || row.WithinHours > maxSetHours {
			return invalidSet("choose each area once with a deadline of 1 to %d hours", maxSetHours)
		}
		seen[row.Area] = true
	}
	return nil
}
