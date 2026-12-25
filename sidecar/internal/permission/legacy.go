package permission

import "strings"

// Legacy holds the settings of 2.7.0 that decide who may act, under their real
// names. All of them disappear in 3.0.
type Legacy struct {
	TrustLevel        string // trust.level: observation | advisory | autonomous
	ExecutionMode     string // sage.databases.execution_mode: auto | approval | manual
	ExecutorEnabled   *bool  // databases[].executor_enabled; nil means enabled
	Tier3Safe         bool   // trust.tier3_safe
	Tier3Moderate     bool   // trust.tier3_moderate
	MaintenanceWindow string // trust.maintenance_window; pass "" if it does not parse
	Grants            []Grant
}

// Grant is one row of sage.sre_family_autonomy.
type Grant struct {
	Family      string // "tuning" | "hygiene" | an incident family
	ActionClass string // "index_create", "vacuum", ...
	Level       int    // 0..3
	Provenance  string // "ledger" | "carried_over" | "grandfathered"
	ChangedBy   string
}

type class struct {
	family, name string
	moderate     bool // needs tier3_moderate, "autonomous" and an open window
	seeded       bool // 2.7.0 itself gave it level 3 at start-up; nobody promotes it
}

// keepable lists the kinds that can run alone, with the classes that made
// pg_sage act in 2.7.0. A kind is kept only if all of its classes ran alone and
// a person had promoted them (freeze is seeded, so there its level counts): an
// upgrade never adds something pg_sage may do alone.
var keepable = []struct {
	kind    Kind
	words   string
	classes []class
}{
	{Upkeep, "routine upkeep", []class{
		{family: "hygiene", name: "vacuum"}, {family: "hygiene", name: "analyze"},
		{family: "wraparound_runway", name: "freeze", seeded: true}}},
	{TableSettings, "table settings", []class{
		{family: "tuning", name: "autovacuum_tuning", moderate: true},
		{family: "tuning", name: "statistics", moderate: true}}},
	{IndexAdd, "new indexes", []class{
		{family: "tuning", name: "index_create", moderate: true}}},
}

const (
	watchMessage = "pg_sage keeps watching this database and changes nothing. " +
		"Choose Ask me first if you want it to offer fixes."
	askMessage     = "pg_sage asks you before each change, as before."
	autoMessage    = "pg_sage now asks you before each change. You can let it do safe things alone."
	keptMessage    = "pg_sage still does this alone, as you allowed: {kinds}. It asks for the rest."
	unknownMessage = "pg_sage could not read its old settings, so it only watches. " +
		"Choose what it may do in Settings."
)

// FromLegacy maps the settings of 2.7.0 to the level, the kinds that stay at
// "act", and the message shown once after the upgrade.
func FromLegacy(old Legacy) (Permission, map[Kind]Permission, string) {
	if old.ExecutorEnabled != nil && !*old.ExecutorEnabled {
		return Watch, nil, watchMessage
	}
	switch old.TrustLevel {
	case "", "observation":
		return Watch, nil, watchMessage
	case "advisory", "autonomous":
	default:
		return Watch, nil, unknownMessage
	}
	switch old.ExecutionMode {
	case "manual":
		return Watch, nil, watchMessage
	case "approval":
		return AskMe, nil, askMessage
	case "", "auto":
		return fromAuto(old)
	}
	return Watch, nil, unknownMessage
}

func fromAuto(old Legacy) (Permission, map[Kind]Permission, string) {
	kept := map[Kind]Permission{}
	var names []string
	for _, k := range keepable {
		if old.allowedAll(k.classes) {
			kept[k.kind] = ActFor
			names = append(names, k.words)
		}
	}
	if len(kept) == 0 {
		return AskMe, nil, autoMessage
	}
	return AskMe, kept, strings.Replace(keptMessage, "{kinds}", strings.Join(names, ", "), 1)
}

func (old Legacy) allowedAll(classes []class) bool {
	for _, c := range classes {
		if !old.ranAlone(c) || !old.promoted(c) {
			return false
		}
	}
	return true
}

// ranAlone reports whether the other settings of 2.7.0 let the class run
// unattended at all.
func (old Legacy) ranAlone(c class) bool {
	if !c.moderate {
		return old.Tier3Safe
	}
	return old.TrustLevel == "autonomous" && old.Tier3Moderate && !old.windowClosed()
}

// windowClosed: unset, "never" and its three aliases never open in 2.7.0.
func (old Legacy) windowClosed() bool {
	switch strings.ToLower(strings.TrimSpace(old.MaintenanceWindow)) {
	case "", "never", "off", "none", "disabled":
		return true
	}
	return false
}

// promoted reports a level 3 that a person granted. Levels that pg_sage gave
// itself at start-up (carried_over, grandfathered) are not a person's choice;
// they count only for a class that it always seeds.
func (old Legacy) promoted(c class) bool {
	for _, g := range old.Grants {
		if g.Family == c.family && g.ActionClass == c.name && g.Level >= 3 &&
			(c.seeded || g.Provenance == "ledger" && byPerson(g.ChangedBy)) {
			return true
		}
	}
	return false
}

// byPerson mirrors earned.humanActor, which decides who may promote in 2.7.0.
func byPerson(actor string) bool {
	actor = strings.TrimSpace(actor)
	for _, prefix := range []string{"pg_sage", "system", "mcp:", "mcp-agent", "stdio"} {
		if strings.HasPrefix(actor, prefix) {
			return false
		}
	}
	return actor != ""
}
