// Package permission is the executable form of the permission rules
// (chapter 04): one row per database, one decision function.
package permission

// Permission is what pg_sage may do on one database.
type Permission string

// Permissions, weakest first.
const (
	Watch  Permission = "watch" // "Watch only"
	AskMe  Permission = "ask"   // "Ask me first", the default for new installs
	ActFor Permission = "act"   // "Do safe things and tell me"
)

// Verdict is what happens to one evaluated fix.
type Verdict string

// Verdicts, weakest first. "refuse" is not silence: the person is told why.
const (
	Refuse Verdict = "refuse"
	Tell   Verdict = "tell"
	Ask    Verdict = "ask"
	Run    Verdict = "run"
)

// Rank orders verdicts: refuse < tell < ask < run; an unknown one is -1.
func (v Verdict) Rank() int {
	switch v {
	case Refuse:
		return 0
	case Tell:
		return 1
	case Ask:
		return 2
	case Run:
		return 3
	}
	return -1
}

// Kind groups changes by what they do to the database.
type Kind string

// Kinds of change.
const (
	Upkeep         Kind = "upkeep"         // vacuum, analyze, freeze
	TableSettings  Kind = "table_settings" // cleanup settings, statistics detail
	IndexAdd       Kind = "index_add"
	IndexRemove    Kind = "index_remove"
	ServerSettings Kind = "server_settings"
	StuckWork      Kind = "stuck_work" // end a session that holds others up
	Schema         Kind = "schema"     // columns, types, user data
	Security       Kind = "security"   // who may read or change what
)

// Kinds lists every kind, safest first.
func Kinds() []Kind {
	return []Kind{Upkeep, TableSettings, IndexAdd, IndexRemove, ServerSettings,
		StuckWork, Schema, Security}
}

// Risk ranks a kind. Kinds with the same rank are not compared.
func (k Kind) Risk() int {
	switch k {
	case Upkeep:
		return 0
	case TableSettings:
		return 1
	case IndexAdd:
		return 2
	}
	return 3
}

// Purpose says why pg_sage wants to touch the database.
type Purpose string

// Purposes. The zero value is a change, the strictest one.
const (
	Change   Purpose = "change"
	Undo     Purpose = "undo"
	JustTell Purpose = "tell"
)

// LearnDays is the length of the learning week.
const LearnDays = 7

// Space is what pg_sage knows about free disk space for this change. A change
// that needs none is SpaceEnough. The zero value counts as unknown.
type Space string

// Space values.
const (
	SpaceEnough  Space = "enough"
	SpaceShort   Space = "short"
	SpaceUnknown Space = "unknown"
)

// Hazard is an item of the always-ask list that a change of an otherwise
// safe kind can still carry. Any value other than NoHazard asks.
type Hazard string

// Hazards.
const (
	NoHazard     Hazard = ""
	DeletesData  Hazard = "deletes_data"
	BlocksWrites Hazard = "blocks_writes" // expected for more than 1 second
	CostsMoney   Hazard = "costs_money"
	NoUndo       Hazard = "no_undo" // cannot be undone, or cannot be checked
)

// Input is everything Decide looks at. Zero values of what pg_sage has to know
// fail towards less freedom: not validated, no privilege, unknown space and
// size, learning week not started. EmergencyStop and Replica hold only what was
// read. When one of them cannot be read, the caller does not guess and does not
// ask Decide: a change that has not started waits ("stop_unknown" or
// "role_unknown") and says so, and a change that runs goes on.
type Input struct {
	Permission    Permission // the level that counts for this kind: Settings.For(kind)
	Kind          Kind
	Purpose       Purpose
	EmergencyStop bool
	Replica       bool
	Validated     bool // pg_sage checked this exact SQL
	Privileged    bool // pg_sage's role may run it
	Space         Space
	AtMost1GB     bool // pg_sage expects the new index to need 1 GB or less
	LearningDay   int  // 1..7 while learning, 8 or more afterwards, 0 not started
	OutsideQuiet  bool // quiet hours are set and it is not that time now
	Critical      bool // an Act now deadline depends on this change
	StuckWorkOK   bool // the opt-in "Stop stuck work after N minutes", and N has passed
	SteppedBack   bool // two undone changes of this kind in 30 days
	Hazard        Hazard
}

// RunState is the part of the shared run states a decision can set.
type RunState string

// Run states set by a decision. Tell and refuse leave it empty: there is no
// change, and the issue itself shows the reason.
const (
	NoRun     RunState = ""
	Waiting   RunState = "waiting"
	Scheduled RunState = "scheduled"
	Running   RunState = "running"
)

// Decision is the one answer. Text and Fix are never empty.
type Decision struct {
	Verdict Verdict
	Reason  Reason
	Text    string   // one plain sentence: why
	Fix     string   // one instruction: what to do about it
	State   RunState // where the change shows up
	Push    bool     // interrupt a person now
}
