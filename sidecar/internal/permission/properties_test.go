package permission_test

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
)

// Each test below walks the whole input space.

func TestNoEmptyReasonAndNeverSilent(t *testing.T) {
	every(t, func(in permission.Input) string {
		for _, d := range []permission.Decision{permission.Decide(in), permission.Approve(in)} {
			switch {
			case d.Verdict.Rank() < 0:
				return "unknown verdict"
			case d.Reason == "" || d.Text == "" || d.Fix == "":
				return "a decision without a reason, a text or a fix"
			case d.Verdict == permission.Ask && d.State != permission.Waiting:
				return "a question that is not shown as waiting"
			case d.Verdict == permission.Run && d.State != permission.Running &&
				d.State != permission.Scheduled:
				return "an allowed change that is neither running nor scheduled"
			case d.Verdict.Rank() < permission.Ask.Rank() && d.State != permission.NoRun:
				return "a change that will not happen has a run state"
			}
		}
		return ""
	})
}

func TestRaisingPermissionNeverWeakens(t *testing.T) {
	every(t, func(in permission.Input) string {
		low := permission.Decide(in)
		for _, higher := range levels[level(in.Permission)+1:] {
			in.Permission = higher
			high := permission.Decide(in)
			if high.Verdict.Rank() < low.Verdict.Rank() {
				return "a higher permission gives a weaker verdict"
			}
			if low.Push && !high.Push {
				return "a higher permission hides a push"
			}
		}
		return ""
	})
}

func level(p permission.Permission) int {
	for i, l := range levels {
		if l == p {
			return i
		}
	}
	return -1
}

// A riskier kind is compared under the same facts. The opt-in for stuck work
// is a permission of its own, so it is off here.
func TestRiskierKindIsNeverEasier(t *testing.T) {
	compared := 0
	facts(func(in permission.Input) {
		if in.StuckWorkOK {
			return
		}
		for _, in.Permission = range levels {
			for _, safer := range kinds {
				for _, riskier := range kinds {
					if safer.Risk() >= riskier.Risk() {
						continue
					}
					a, b := in, in
					a.Kind, b.Kind = safer, riskier
					if permission.Decide(b).Verdict.Rank() > permission.Decide(a).Verdict.Rank() {
						t.Fatalf("%s is easier than %s\ninput: %+v", riskier, safer, in)
					}
					compared++
				}
			}
		}
	})
	if compared == 0 {
		t.Fatal("nothing was compared")
	}
}

func TestAlwaysAskNeverRuns(t *testing.T) {
	always := map[permission.Kind]bool{permission.IndexRemove: true, permission.Schema: true,
		permission.ServerSettings: true, permission.Security: true, "something_new": true}
	every(t, func(in permission.Input) string {
		if in.Purpose == permission.Change && permission.Decide(in).Verdict == permission.Run {
			switch {
			case always[in.Kind] || in.Hazard != permission.NoHazard:
				return "an always-ask change runs without a yes"
			case in.Kind == permission.StuckWork && !in.StuckWorkOK:
				return "stuck work is ended without the opt-in"
			case in.Permission != permission.ActFor:
				return "a change runs although nobody chose that"
			}
		}
		return ""
	})
}

func TestCriticalDeadlineAlwaysReachesAPerson(t *testing.T) {
	every(t, func(in permission.Input) string {
		d := permission.Decide(in)
		if d.Push != in.Critical {
			return "push does not follow the critical deadline"
		}
		if !in.Critical {
			return ""
		}
		if d.Reason == permission.StillLearning || d.State == permission.Scheduled {
			return "a critical deadline waits"
		}
		return ""
	})
}

func TestEmergencyStop(t *testing.T) {
	every(t, func(in permission.Input) string {
		if !in.EmergencyStop {
			return ""
		}
		d, approved := permission.Decide(in), permission.Approve(in)
		in.EmergencyStop = false
		without := permission.Decide(in)
		switch {
		case in.Purpose == permission.Change &&
			(d.Verdict != permission.Refuse || approved.Verdict != permission.Refuse):
			return "a change is not refused during an emergency stop"
		case in.Purpose != permission.Change && d != without:
			return "an emergency stop changes undo or telling"
		}
		return ""
	})
}

// Undo is offered at every level; only facts can hold it back.
func TestUndoAndTellingIgnorePermission(t *testing.T) {
	every(t, func(in permission.Input) string {
		v := permission.Decide(in).Verdict
		possible := !in.Replica && in.Validated && in.Privileged &&
			in.Space != permission.SpaceShort
		switch {
		case in.Purpose == permission.JustTell && v != permission.Tell:
			return "telling is held back"
		case in.Purpose == permission.Undo && (v == permission.Run) != possible:
			return "undo depends on something other than replica, SQL, privilege and space"
		}
		return ""
	})
}

func TestApproveOnlyAnswersQuestions(t *testing.T) {
	every(t, func(in permission.Input) string {
		before, after := permission.Decide(in), permission.Approve(in)
		switch {
		case before.Verdict == permission.Ask && after.Verdict != permission.Run:
			return "a yes does not lead to a run"
		case before.Verdict != permission.Ask && after != before:
			return "a yes changes more than a question"
		}
		return ""
	})
}
