package earned

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

// The header counts these modes, so they must agree with the permission a
// person chose: "Ask me first" beside "36 watch only" is a contradiction.
// No concurrent access tests: ModeOf is a pure function of its arguments.

func permittedCeiling(level permission.Permission, edit func(*Ceiling)) Ceiling {
	c := modeCeiling(policy.TrustAdvisory, policy.ExecutionAuto, true, false)
	if level == permission.AskMe {
		c.ExecutionMode = policy.ExecutionApproval
	}
	if level == permission.ActFor {
		c.TrustLevel = policy.TrustAutonomous
	}
	c.Permission = &permission.Record{Level: level,
		LearningStarted: modeEpoch.AddDate(0, 0, -30)}
	c.Actions = map[ActionClass][]permission.Action{}
	safe := ClassContract{RiskTier: policy.RiskSafe, ChangeClass: policy.ChangeAnalyze,
		Rollback: policy.RollbackNoRollbackNeeded}
	index := c.Contracts[ClassIndexCreate]
	for class, contract := range map[ActionClass]ClassContract{ClassAnalyze: safe,
		ClassIndexCreate: index, ClassIndexDrop: index} {
		kind := map[ActionClass]permission.Kind{ClassAnalyze: permission.Upkeep,
			ClassIndexCreate: permission.IndexAdd, ClassIndexDrop: permission.IndexRemove}[class]
		c.Actions[class] = []permission.Action{{Purpose: permission.Change, Kind: kind}}
		c.Contracts[class] = contract
	}
	if edit != nil {
		edit(&c)
	}
	return c
}

func TestModeFollowsThePermission(t *testing.T) {
	unset := func(class ActionClass) TrustRow {
		row := selfRow(class, L1)
		row.Unset = true
		return row
	}
	for _, tc := range []modeCase{
		{"ask, unset index", unset(ClassIndexCreate), permittedCeiling(permission.AskMe, nil),
			ModeAsksFirst, "Ask me first"},
		{"ask, irreversible", unset(ClassRetention), permittedCeiling(permission.AskMe, nil),
			ModeAsksFirst, "Ask me first"},
		{"act, unset upkeep", unset(ClassAnalyze), permittedCeiling(permission.ActFor, nil),
			ModeActsThenTells, "permission"},
		{"act, demoted upkeep", selfRow(ClassAnalyze, L1),
			permittedCeiling(permission.ActFor, nil), ModeAsksFirst, "earned level L1"},
		{"act, upkeep switched off", unset(ClassAnalyze), permittedCeiling(permission.ActFor,
			func(c *Ceiling) { c.Tier3Safe = false }), ModeObserves, "tier3_safe is off"},
		{"act, index without the switch", unset(ClassIndexCreate),
			permittedCeiling(permission.ActFor, nil), ModeAsksFirst, "tier3_moderate is off"},
		{"act, always asks", unset(ClassIndexDrop), permittedCeiling(permission.ActFor, nil),
			ModeAsksFirst, "always"},
		{"watch", unset(ClassAnalyze), permittedCeiling(permission.Watch, func(c *Ceiling) {
			c.TrustLevel = policy.TrustObservation
		}), ModeObserves, "observation"},
		{"ask, stopped", unset(ClassAnalyze), permittedCeiling(permission.AskMe,
			func(c *Ceiling) { c.EmergencyStop = true }), ModeObserves, "emergency stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ModeOf(tc.row, tc.ceil)
			if got.Name != tc.want {
				t.Fatalf("mode = %s %v, want %s", got.Name, got.Because, tc.want)
			}
			if !strings.Contains(strings.Join(got.Because, "; "), tc.because) {
				t.Fatalf("because = %v, want %q", got.Because, tc.because)
			}
		})
	}
}
