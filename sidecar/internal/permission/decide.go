package permission

// Decide is the only place that says what happens to an evaluated fix.
// Order: telling, refusals, undo, limits that leave only telling, questions,
// and last the permission to run.
func Decide(in Input) Decision {
	if in.Purpose == JustTell {
		return decision(Tell, Telling, in)
	}
	if r, held := refusal(in); held {
		return decision(Refuse, r, in)
	}
	if in.Purpose == Undo {
		return undo(in)
	}
	if r, held := tellOnly(in); held {
		return decision(Tell, r, in)
	}
	if r, held := question(in); held {
		return decision(Ask, r, in)
	}
	return run(in, Allowed)
}

// Approve decides again when a person has pressed "Do it", at the moment the
// change would start. A yes answers a question; it does not lift a refusal, a
// missing privilege, missing space or "Watch only".
func Approve(in Input) Decision {
	d := Decide(in)
	if d.Verdict != Ask {
		return d
	}
	return run(in, YouSaidYes)
}

func refusal(in Input) (Reason, bool) {
	switch {
	case in.EmergencyStop && in.Purpose != Undo:
		return StopIsOn, true
	case in.Replica:
		return ReadOnlyCopy, true
	case !in.Validated:
		return SQLNotChecked, true
	}
	return "", false
}

// undo that a person asks for runs at every permission level and during an
// emergency stop. pg_sage itself starts none under "Watch only", nor while the
// stop is on or cannot be read; it asks instead. Decide does not know who asks,
// so that is up to the caller. Undo never waits for
// quiet hours: the change it reverses is already in place. To undo the removal
// of an index is to build it, so it needs disk space too.
func undo(in Input) Decision {
	if r, held := impossible(in); held {
		return decision(Tell, r, in)
	}
	d := decision(Run, UndoRuns, in)
	d.State = Running
	return d
}

func tellOnly(in Input) (Reason, bool) {
	switch {
	case in.Permission == Watch:
		return OnlyWatching, true
	case in.Permission != AskMe && in.Permission != ActFor:
		return LevelUnknown, true
	}
	return impossible(in)
}

// impossible names what would make the SQL itself fail.
func impossible(in Input) (Reason, bool) {
	switch {
	case !in.Privileged:
		return NoPrivilege, true
	case in.Space == SpaceShort:
		return NoSpace, true
	}
	return "", false
}

// question returns the most specific reason to ask, if there is one.
func question(in Input) (Reason, bool) {
	if r, asks := hazardReason(in.Hazard); asks {
		return r, true
	}
	switch in.Kind {
	case IndexRemove, ServerSettings, Schema, Security:
		return AlwaysAsks, true
	case Upkeep, TableSettings, IndexAdd, StuckWork:
	default:
		return KindUnknown, true
	}
	switch {
	case in.Permission == AskMe:
		return YouSaidAsk, true
	case in.SteppedBack:
		return SteppedBackAsks, true
	case in.Kind == StuckWork && !in.StuckWorkOK:
		return StuckWorkOff, true
	case in.Kind == IndexAdd && !in.AtMost1GB && in.Space != SpaceEnough:
		return SpaceNotKnown, true
	case learns(in.Kind) && in.LearningDay <= LearnDays && !in.Critical:
		return StillLearning, true
	}
	return "", false
}

// learns reports the kinds that wait for the learning week. Upkeep runs from
// the first day; ending stuck work has its own opt-in.
func learns(k Kind) bool { return k == IndexAdd || k == TableSettings }

func hazardReason(h Hazard) (Reason, bool) {
	switch h {
	case NoHazard:
		return "", false
	case DeletesData:
		return AsksDeletes, true
	case BlocksWrites:
		return AsksBlocks, true
	case CostsMoney:
		return AsksMoney, true
	}
	return AsksNoUndo, true
}

// run starts now or in the quiet hours. A critical deadline and stuck work
// never wait for them.
func run(in Input, why Reason) Decision {
	d := decision(Run, why, in)
	d.State = Running
	if in.OutsideQuiet && !in.Critical && in.Kind != StuckWork {
		d = decision(Run, AllowedLater, in)
		d.State = Scheduled
	}
	return d
}
