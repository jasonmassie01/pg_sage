package earned

import (
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

// permittedMode is a class's mode under the permission a person chose for
// the database, or false without one. As in the gate, "Ask me first" asks
// whatever the ledger's level is, and a change that "Do safe things and tell
// me" allows runs or asks: neither only watches.
func permittedMode(row TrustRow, c ClassContract, trust string, ceil Ceiling) (Mode, bool) {
	if ceil.Permission == nil || c.RiskTier == policy.RiskReadOnly {
		return Mode{}, false
	}
	switch ceil.Permission.Level {
	case permission.AskMe:
		return Mode{Name: ModeAsksFirst,
			Because: []string{"permission is Ask me first"}}, true
	case permission.ActFor:
		return actMode(row, c, trust, ceil), true
	}
	return Mode{}, false
}

func actMode(row TrustRow, c ClassContract, trust string, ceil Ceiling) Mode {
	for _, a := range ceil.Actions[row.Class] {
		// Free space and access belong to one change, not to the class.
		d := permission.Decide(permission.Input{Purpose: permission.Change,
			Permission: permission.ActFor, Kind: a.Kind, Hazard: a.Hazard,
			Validated: true, Privileged: true, Space: permission.SpaceEnough,
			LearningDay: ceil.Permission.Day(ceil.Now),
			SteppedBack: ceil.Permission.RequiresReview(a.Kind)})
		if d.Verdict != permission.Run {
			return Mode{Name: ModeAsksFirst, Because: []string{d.Text}}
		}
	}
	allowed := row.Unset && len(row.Downgrades) == 0
	if allowed {
		level := L3
		row.Level, row.Effective = level, &level
	}
	m := classMode(row, c, trust, ceil)
	if m.Name == ModeObserves {
		m.Name = ModeAsksFirst
	} else if allowed {
		m.Because = append([]string{"permission allows it"}, m.Because...)
	}
	return m
}

// classMode is the mode that the tier, the switches and the ledger give.
func classMode(row TrustRow, c ClassContract, trust string, ceil Ceiling) Mode {
	base := tierVerdict(row, c, trust, ceil)
	if base.verdict == verdictExecute {
		base = boundVerdict(c, ceil, base)
	}
	return ledgerMode(row, c, ceil, base)
}
