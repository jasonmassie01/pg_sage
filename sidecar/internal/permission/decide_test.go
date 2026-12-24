package permission_test

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/permission"
)

// TestTable is the table of chapter 04, section 2.1, written out.
func TestTable(t *testing.T) {
	const tell, ask, run = permission.Tell, permission.Ask, permission.Run
	rows := []struct {
		kind                      permission.Kind
		watch, ask, learning, act permission.Verdict
	}{
		{permission.Upkeep, tell, ask, run, run},
		{permission.IndexAdd, tell, ask, ask, run},
		{permission.TableSettings, tell, ask, ask, run},
		{permission.ServerSettings, tell, ask, ask, ask},
		{permission.IndexRemove, tell, ask, ask, ask},
		{permission.Schema, tell, ask, ask, ask},
		{permission.Security, tell, ask, ask, ask},
		{permission.StuckWork, tell, ask, ask, ask},
	}
	if len(rows) != len(permission.Kinds()) {
		t.Fatalf("%d rows for %d kinds", len(rows), len(permission.Kinds()))
	}
	for _, r := range rows {
		learn := calm(permission.ActFor, r.kind)
		learn.LearningDay = 4
		for name, c := range map[string]struct {
			in   permission.Input
			want permission.Verdict
		}{
			"watch":         {calm(permission.Watch, r.kind), r.watch},
			"ask":           {calm(permission.AskMe, r.kind), r.ask},
			"act, learning": {learn, r.learning},
			"act":           {calm(permission.ActFor, r.kind), r.act},
		} {
			if got := permission.Decide(c.in); got.Verdict != c.want {
				t.Errorf("%s, %s: %s (%s), want %s", r.kind, name, got.Verdict, got.Reason, c.want)
			}
		}
	}
}

type factCase struct {
	level   permission.Permission
	kind    permission.Kind
	edit    func(*permission.Input)
	verdict permission.Verdict
	reason  permission.Reason
	state   permission.RunState
	push    bool
}

// TestFacts changes one fact at a time.
func TestFacts(t *testing.T) {
	for _, cases := range []map[string]factCase{limitCases(), timeCases(), otherCases()} {
		for name, c := range cases {
			in := calm(c.level, c.kind)
			c.edit(&in)
			d := permission.Decide(in)
			if d.Verdict != c.verdict || d.Reason != c.reason || d.State != c.state ||
				d.Push != c.push {
				t.Errorf("%s: got %s/%s/%q/push=%v, want %s/%s/%q/push=%v", name, d.Verdict,
					d.Reason, d.State, d.Push, c.verdict, c.reason, c.state, c.push)
			}
		}
	}
}

const (
	act = permission.ActFor
	idx = permission.IndexAdd
)

func limitCases() map[string]factCase {
	return map[string]factCase{
		"emergency stop": {act, idx, func(i *permission.Input) { i.EmergencyStop = true },
			"refuse", permission.StopIsOn, "", false},
		"replica": {act, idx, func(i *permission.Input) { i.Replica = true },
			"refuse", permission.ReadOnlyCopy, "", false},
		"SQL not checked": {act, idx, func(i *permission.Input) { i.Validated = false },
			"refuse", permission.SQLNotChecked, "", false},
		"no privilege": {act, idx, func(i *permission.Input) { i.Privileged = false },
			"tell", permission.NoPrivilege, "", false},
		"no space": {act, idx, func(i *permission.Input) { i.Space = permission.SpaceShort },
			"tell", permission.NoSpace, "", false},
		"unknown space, small index": {act, idx,
			func(i *permission.Input) { i.Space, i.AtMost1GB = permission.SpaceUnknown, true },
			"run", permission.Allowed, "running", false},
		"unknown space, large index": {act, idx,
			func(i *permission.Input) { i.Space = permission.SpaceUnknown },
			"ask", permission.SpaceNotKnown, "waiting", false},
		"enough space, large index": {act, idx, func(*permission.Input) {},
			"run", permission.Allowed, "running", false},
	}
}

func timeCases() map[string]factCase {
	return map[string]factCase{
		"last learning day": {act, idx, func(i *permission.Input) { i.LearningDay = 7 },
			"ask", permission.StillLearning, "waiting", false},
		"last learning day, critical": {act, idx,
			func(i *permission.Input) { i.LearningDay, i.Critical = 7, true },
			"run", permission.Allowed, "running", true},
		"outside quiet hours": {act, idx, func(i *permission.Input) { i.OutsideQuiet = true },
			"run", permission.AllowedLater, "scheduled", false},
		"outside quiet hours, critical": {act, permission.Upkeep,
			func(i *permission.Input) { i.OutsideQuiet, i.Critical = true, true },
			"run", permission.Allowed, "running", true},
		"critical, ask": {permission.AskMe, permission.Upkeep,
			func(i *permission.Input) { i.Critical, i.LearningDay = true, 1 },
			"ask", permission.YouSaidAsk, "waiting", true},
		"critical, watch": {permission.Watch, permission.Upkeep,
			func(i *permission.Input) { i.Critical = true },
			"tell", permission.OnlyWatching, "", true},
	}
}

func otherCases() map[string]factCase {
	return map[string]factCase{
		"stepped back, critical": {act, permission.Upkeep,
			func(i *permission.Input) { i.SteppedBack, i.Critical = true, true },
			"ask", permission.SteppedBackAsks, "waiting", true},
		"index removal": {act, permission.IndexRemove, func(*permission.Input) {},
			"ask", permission.AlwaysAsks, "waiting", false},
		"server settings": {act, permission.ServerSettings, func(*permission.Input) {},
			"ask", permission.AlwaysAsks, "waiting", false},
		"schema": {act, permission.Schema, func(*permission.Input) {},
			"ask", permission.AlwaysAsks, "waiting", false},
		"security": {act, permission.Security, func(*permission.Input) {},
			"ask", permission.AlwaysAsks, "waiting", false},
		"stepped back": {act, permission.Upkeep,
			func(i *permission.Input) { i.SteppedBack = true },
			"ask", permission.SteppedBackAsks, "waiting", false},
		"stuck work, opted in, outside quiet hours": {act, permission.StuckWork,
			func(i *permission.Input) { i.StuckWorkOK, i.OutsideQuiet = true, true },
			"run", permission.Allowed, "running", false},
		"stuck work, opted in, ask": {permission.AskMe, permission.StuckWork,
			func(i *permission.Input) { i.StuckWorkOK = true },
			"ask", permission.YouSaidAsk, "waiting", false},
		"blocks writes": {act, permission.TableSettings,
			func(i *permission.Input) { i.Hazard = permission.BlocksWrites },
			"ask", permission.AsksBlocks, "waiting", false},
		"undo, watch only, during a stop": {permission.Watch, idx, func(i *permission.Input) {
			i.Purpose, i.EmergencyStop, i.OutsideQuiet = permission.Undo, true, true
		}, "run", permission.UndoRuns, "running", false},
		"undo without privilege": {act, idx, func(i *permission.Input) {
			i.Purpose, i.Privileged = permission.Undo, false
		}, "tell", permission.NoPrivilege, "", false},
		"undo that would fill the disk": {act, permission.IndexRemove, func(i *permission.Input) {
			i.Purpose, i.Space = permission.Undo, permission.SpaceShort
		}, "tell", permission.NoSpace, "", false},
	}
}

func TestUnknownInputsGetLessFreedom(t *testing.T) {
	if d := permission.Decide(permission.Input{}); d.Verdict != permission.Refuse {
		t.Errorf("zero input: %s, want refuse", d.Verdict)
	}
	for _, level := range []permission.Permission{"", "auto", "ACT"} {
		d := permission.Decide(calm(level, permission.Upkeep))
		if d.Verdict != permission.Tell || d.Reason != permission.LevelUnknown {
			t.Errorf("permission %q: %s/%s", level, d.Verdict, d.Reason)
		}
	}
	in := calm(permission.ActFor, permission.Upkeep)
	in.Hazard = "a hazard nobody listed"
	if d := permission.Decide(in); d.Verdict != permission.Ask {
		t.Errorf("unknown hazard: %s, want ask", d.Verdict)
	}
	in = calm(permission.ActFor, permission.IndexAdd)
	in.Space = ""
	if d := permission.Decide(in); d.Reason != permission.SpaceNotKnown {
		t.Errorf("space and size unknown: %s, want %s", d.Reason, permission.SpaceNotKnown)
	}
	for _, purpose := range []permission.Purpose{"", "UNDO"} {
		in = calm(permission.Watch, permission.IndexAdd)
		in.Purpose = purpose
		if d := permission.Decide(in); d.Reason != permission.OnlyWatching {
			t.Errorf("purpose %q: %s/%s, want a change that is only told", purpose, d.Verdict,
				d.Reason)
		}
	}
	in = calm(permission.ActFor, permission.IndexAdd)
	in.LearningDay = -1
	if d := permission.Decide(in); d.Reason != permission.StillLearning {
		t.Errorf("day -1: %s, want %s", d.Reason, permission.StillLearning)
	}
	if permission.Verdict("maybe").Rank() != -1 {
		t.Error("an unknown verdict has a rank")
	}
}

func TestLearningTextNamesTheDay(t *testing.T) {
	in := calm(permission.ActFor, permission.IndexAdd)
	for dayNo, want := range map[int]string{0: "day 1 of 7", 4: "day 4 of 7", 7: "day 7 of 7"} {
		in.LearningDay = dayNo
		if d := permission.Decide(in); !strings.Contains(d.Text, want) {
			t.Errorf("day %d: %q does not say %q", dayNo, d.Text, want)
		}
	}
}

// TestReasonTexts holds the dictionary to the same words as a card.
func TestReasonTexts(t *testing.T) {
	seen := map[string]permission.Reason{}
	reached := map[permission.Reason]string{}
	every(t, func(in permission.Input) string {
		for _, d := range []permission.Decision{permission.Decide(in), permission.Approve(in)} {
			if _, ok := reached[d.Reason]; !ok {
				reached[d.Reason] = d.Text + " " + d.Fix
			}
		}
		return ""
	})
	broken := calm("?", permission.Upkeep)
	reached[permission.LevelUnknown] = permission.Decide(broken).Text
	for _, r := range permission.Reasons() {
		text, ok := reached[r]
		if !ok {
			t.Errorf("reason %s cannot be reached", r)
			continue
		}
		if other, dup := seen[text]; dup {
			t.Errorf("reasons %s and %s have the same text", r, other)
		}
		seen[text] = r
		if bad := card.Lint(text); len(bad) > 0 {
			t.Errorf("%s: banned words %v in %q", r, bad, text)
		}
		if g := card.Grade(text); g > card.MaxGrade {
			t.Errorf("%s: reading grade %.1f: %q", r, g, text)
		}
	}
}
