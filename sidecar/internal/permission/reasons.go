package permission

import (
	"strconv"
	"strings"
)

// Reason is the stable code behind a decision. People see Text and Fix.
type Reason string

// Reasons.
const (
	Telling         Reason = "telling"
	StopIsOn        Reason = "emergency_stop"
	ReadOnlyCopy    Reason = "replica"
	SQLNotChecked   Reason = "sql_not_validated"
	UndoRuns        Reason = "undo"
	OnlyWatching    Reason = "watch_only"
	LevelUnknown    Reason = "permission_unknown"
	NoPrivilege     Reason = "missing_privilege"
	NoSpace         Reason = "not_enough_space"
	YouSaidAsk      Reason = "ask_first"
	AlwaysAsks      Reason = "always_ask"
	KindUnknown     Reason = "kind_unknown"
	AsksDeletes     Reason = "deletes_data"
	AsksBlocks      Reason = "blocks_writes"
	AsksMoney       Reason = "costs_money"
	AsksNoUndo      Reason = "no_undo"
	SteppedBackAsks Reason = "stepped_back"
	SpaceNotKnown   Reason = "space_unknown"
	StillLearning   Reason = "learning_week"
	StuckWorkOff    Reason = "stuck_work_off"
	Allowed         Reason = "allowed"
	AllowedLater    Reason = "allowed_in_quiet_hours"
	YouSaidYes      Reason = "approved"
)

type words struct{ text, fix string }

const (
	nothingToDo = "You don't need to do anything."
	choose      = "Press Do it or Not now."
)

// dictionary holds the only sentence and the only fix for each reason.
var dictionary = map[Reason]words{
	Telling: {"There is no change here that pg_sage can make for you.",
		"Read the issue to see what you can do."},
	StopIsOn: {"All changes are stopped on this database, so nothing runs.",
		"Press Resume changes when you are ready."},
	ReadOnlyCopy: {"This is a read-only copy, so it cannot be changed here.",
		"Connect pg_sage to the main database."},
	SQLNotChecked: {"pg_sage could not check that this SQL is safe, so it will not run it.",
		"Ask a developer to look at the SQL in Details."},
	UndoRuns: {"pg_sage puts things back the way they were.", nothingToDo},
	OnlyWatching: {"pg_sage only watches this database, so it changed nothing.",
		"Choose Ask me first if you want pg_sage to offer fixes."},
	LevelUnknown: {"pg_sage could not read what it may do here, so it only watches.",
		"Choose what pg_sage may do in Settings."},
	NoPrivilege: {"pg_sage is not allowed to make this change yet.",
		"Run the script shown here, then press I ran it, check again."},
	NoSpace: {"There is not enough free disk space for this change.",
		"Free some disk space, then check again."},
	YouSaidAsk:  {"You asked pg_sage to check with you before each change.", choose},
	AlwaysAsks:  {"pg_sage always asks before this kind of change.", choose},
	KindUnknown: {"pg_sage does not know this kind of change, so it asks first.", choose},
	AsksDeletes: {"This change deletes data, so pg_sage asks first.", choose},
	AsksBlocks:  {"This change can make your app wait, so pg_sage asks first.", choose},
	AsksMoney:   {"This change can cost money, so pg_sage asks first.", choose},
	AsksNoUndo: {"pg_sage cannot undo this change or check that it helped, so it asks first.",
		choose},
	SteppedBackAsks: {"Two changes like this were undone in 30 days, so pg_sage asks again.",
		choose},
	SpaceNotKnown: {"pg_sage cannot see how much disk space is free, and this index can be large.",
		"Check the free disk space, then press Do it or Not now."},
	StillLearning: {"pg_sage is still learning this database: day {day} of 7.", choose},
	StuckWorkOff:  {"You have not allowed pg_sage to end stuck sessions by itself.", choose},
	Allowed: {"You allowed this kind of change, so pg_sage does it and tells you.",
		nothingToDo},
	AllowedLater: {"This change runs in your next quiet hours.", nothingToDo},
	YouSaidYes:   {"You said yes, so pg_sage makes this change.", nothingToDo},
}

// Explain is shared by recorded decisions and the permission control.
func Explain(code string) (sentence, fix string, ok bool) {
	sentence, fix = Words(Reason(code))
	return sentence, fix, sentence != ""
}

func decision(v Verdict, r Reason, in Input) Decision {
	w := dictionary[r]
	d := Decision{Verdict: v, Reason: r, Text: w.text, Fix: w.fix, Push: in.Critical}
	if r == StillLearning {
		day := strconv.Itoa(min(max(in.LearningDay, 1), LearnDays))
		d.Text = strings.Replace(d.Text, "{day}", day, 1)
	}
	if v == Ask {
		d.State = Waiting
	}
	return d
}
