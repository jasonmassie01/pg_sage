package permission_test

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
)

// The finite input space. Every list includes the unknown or unset value.
var (
	levels = []permission.Permission{permission.Watch, permission.AskMe, permission.ActFor}
	kinds  = append(permission.Kinds(), "something_new")
	goals  = []permission.Purpose{permission.Change, permission.Undo, permission.JustTell}
	spaces = []permission.Space{permission.SpaceEnough, permission.SpaceShort,
		permission.SpaceUnknown}
	learning = []int{0, 1, permission.LearnDays, permission.LearnDays + 1}
	hazards  = []permission.Hazard{permission.NoHazard, permission.DeletesData,
		permission.BlocksWrites, permission.CostsMoney, permission.NoUndo}
)

const switches = 9

// inputs is the size of the space: 2,488,320.
var inputs = len(levels) * len(kinds) * len(goals) * len(spaces) * len(learning) *
	len(hazards) * (1 << switches)

// facts calls visit for every combination except permission and kind.
func facts(visit func(permission.Input)) {
	for _, goal := range goals {
		for _, space := range spaces {
			for _, dayNo := range learning {
				for _, hazard := range hazards {
					for bits := 0; bits < 1<<switches; bits++ {
						on := func(n int) bool { return bits&(1<<n) != 0 }
						visit(permission.Input{Purpose: goal, Space: space,
							LearningDay: dayNo, Hazard: hazard, EmergencyStop: on(0),
							Replica: on(1), Validated: on(2), Privileged: on(3),
							AtMost1GB: on(4), OutsideQuiet: on(5), Critical: on(6),
							StuckWorkOK: on(7), SteppedBack: on(8)})
					}
				}
			}
		}
	}
}

// every calls check for the whole space and proves that it did.
func every(t *testing.T, check func(permission.Input) string) {
	t.Helper()
	seen := 0
	facts(func(in permission.Input) {
		for _, in.Permission = range levels {
			for _, in.Kind = range kinds {
				seen++
				if problem := check(in); problem != "" {
					t.Fatalf("%s\ninput: %+v\ndecision: %+v", problem, in, permission.Decide(in))
				}
			}
		}
	})
	if seen != inputs {
		t.Fatalf("checked %d inputs, want %d", seen, inputs)
	}
}

// calm is an input in which nothing stands in the way.
func calm(level permission.Permission, kind permission.Kind) permission.Input {
	return permission.Input{Permission: level, Kind: kind, Purpose: permission.Change,
		Validated: true, Privileged: true, Space: permission.SpaceEnough,
		LearningDay: permission.LearnDays + 1}
}
