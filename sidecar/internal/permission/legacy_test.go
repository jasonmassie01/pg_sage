package permission_test

import (
	"maps"
	"testing"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/permission"
)

type (
	legacy = permission.Legacy
	grant  = permission.Grant
	kept   = map[permission.Kind]permission.Permission
)

func by(actor, family, class string) grant {
	return grant{Family: family, ActionClass: class, Level: 3, Provenance: "ledger",
		ChangedBy: actor}
}

const admin = "user:1:admin@example.com"

var off, on = false, true

// full is 2.7.0 with every switch open.
func full(g ...grant) legacy {
	return legacy{TrustLevel: "autonomous", ExecutionMode: "auto", ExecutorEnabled: &on,
		Tier3Safe: true, Tier3Moderate: true, MaintenanceWindow: "nights", Grants: g}
}

func with(l legacy, edit func(*legacy)) legacy {
	edit(&l)
	return l
}

type legacyCase struct {
	old   legacy
	level permission.Permission
	kept  kept
}

func TestFromLegacy(t *testing.T) {
	for _, cases := range []map[string]legacyCase{plainSettings(), grants(), closedSwitches()} {
		for name, c := range cases {
			level, got, message := permission.FromLegacy(c.old)
			if level != c.level || !maps.Equal(got, c.kept) {
				t.Errorf("%s: %s %v, want %s %v", name, level, got, c.level, c.kept)
			}
			if bad := card.Lint(message); message == "" || len(bad) > 0 ||
				card.Grade(message) > card.MaxGrade {
				t.Errorf("%s: message %q, banned %v, grade %.1f", name, message, bad,
					card.Grade(message))
			}
		}
	}
}

func plainSettings() map[string]legacyCase {
	return map[string]legacyCase{
		"2.7.0 defaults": {legacy{TrustLevel: "observation", ExecutionMode: "auto",
			Tier3Safe: true}, "watch", nil},
		"nothing set": {legacy{}, "watch", nil},
		"approval":    {legacy{TrustLevel: "advisory", ExecutionMode: "approval"}, "ask", nil},
		"watching, approval": {legacy{TrustLevel: "observation", ExecutionMode: "approval"},
			"watch", nil},
		"manual":        {legacy{TrustLevel: "autonomous", ExecutionMode: "manual"}, "watch", nil},
		"auto":          {full(), "ask", nil},
		"unset mode":    {legacy{TrustLevel: "advisory"}, "ask", nil},
		"unknown trust": {legacy{TrustLevel: "yolo", ExecutionMode: "auto"}, "watch", nil},
		"unknown mode":  {legacy{TrustLevel: "advisory", ExecutionMode: "yolo"}, "watch", nil},
	}
}

func grants() map[string]legacyCase {
	vacuum, analyze := by(admin, "hygiene", "vacuum"), by(admin, "hygiene", "analyze")
	freeze := grant{"wraparound_runway", "freeze", 3, "carried_over", "pg_sage"}
	seeded := grant{"hygiene", "vacuum", 3, "grandfathered", "pg_sage"}
	return map[string]legacyCase{
		"index promoted": {full(by(admin, "tuning", "index_create")), "ask",
			kept{"index_add": "act"}},
		"upkeep promoted": {full(vacuum, analyze, freeze), "ask", kept{"upkeep": "act"}},
		"upkeep promoted, advisory": {with(full(vacuum, analyze, freeze),
			func(l *legacy) { l.TrustLevel = "advisory" }), "ask", kept{"upkeep": "act"}},
		"upkeep without freeze": {full(vacuum, analyze), "ask", nil},
		"upkeep, vacuum seeded": {full(seeded, analyze, freeze), "ask", nil},
		"only analyze":          {full(analyze), "ask", nil},
		"drop promoted":         {full(by(admin, "hygiene", "index_drop")), "ask", nil},
		"carried over": {full(grant{"tuning", "index_create", 3, "carried_over", "pg_sage"}),
			"ask", nil},
		"grandfathered": {full(grant{"tuning", "index_create", 3, "grandfathered", admin}),
			"ask", nil},
		"only level 2":   {full(grant{"tuning", "index_create", 2, "ledger", admin}), "ask", nil},
		"wrong family":   {full(by(admin, "plan_regression", "index_create")), "ask", nil},
		"set by pg_sage": {full(by("pg_sage", "tuning", "index_create")), "ask", nil},
		"set by nobody":  {full(by("  ", "tuning", "index_create")), "ask", nil},
		"set by an agent": {full(by("mcp-agent", "tuning", "index_create"),
			by("mcp:user:1", "tuning", "index_create"), by("stdio", "tuning", "index_create"),
			by(" system", "tuning", "index_create")), "ask", nil},
	}
}

func TestQuietHours(t *testing.T) {
	for window, want := range map[string]string{"": "", " Never": "", "off": "", "none": "",
		"DISABLED": "", "Always": "", " Mon-Fri 01:00-05:00 ": "Mon-Fri 01:00-05:00"} {
		if got := (legacy{MaintenanceWindow: window}).QuietHours(); got != want {
			t.Errorf("window %q: quiet hours %q, want %q", window, got, want)
		}
	}
}

// closedSwitches: the index class is at level 3, but 2.7.0 did not act on it.
func closedSwitches() map[string]legacyCase {
	index := full(by(admin, "tuning", "index_create"))
	return map[string]legacyCase{
		"executor off": {with(index, func(l *legacy) { l.ExecutorEnabled = &off }), "watch", nil},
		"approval":     {with(index, func(l *legacy) { l.ExecutionMode = "approval" }), "ask", nil},
		"window never": {with(index, func(l *legacy) { l.MaintenanceWindow = " Never " }),
			"ask", nil},
		"window off":  {with(index, func(l *legacy) { l.MaintenanceWindow = "off" }), "ask", nil},
		"window none": {with(index, func(l *legacy) { l.MaintenanceWindow = "None" }), "ask", nil},
		"window disabled": {with(index, func(l *legacy) { l.MaintenanceWindow = "disabled" }),
			"ask", nil},
		"window unset": {with(index, func(l *legacy) { l.MaintenanceWindow = "" }), "ask", nil},
		"moderate off": {with(index, func(l *legacy) { l.Tier3Moderate = false }), "ask", nil},
		"advisory":     {with(index, func(l *legacy) { l.TrustLevel = "advisory" }), "ask", nil},
	}
}

// TestUpgradeNeverWidens walks all combinations of old settings and grants: a
// kind may stay at "act" only where 2.7.0 ran that work alone.
func TestUpgradeNeverWidens(t *testing.T) {
	seen, acted := 0, 0
	classes := [][2]string{{"hygiene", "vacuum"}, {"hygiene", "analyze"},
		{"wraparound_runway", "freeze"},
		{"tuning", "index_create"}, {"tuning", "autovacuum_tuning"}, {"tuning", "statistics"},
		{"hygiene", "index_drop"}, {"tuning", "config_guc"}}
	for _, trust := range []string{"", "observation", "advisory", "autonomous", "?"} {
		for _, mode := range []string{"", "auto", "approval", "manual", "?"} {
			for _, enabled := range []*bool{nil, &off} {
				for _, window := range []string{"", "never", "off", "always"} {
					for bits := 0; bits < 1<<10; bits++ {
						old := legacy{TrustLevel: trust, ExecutionMode: mode, ExecutorEnabled: enabled,
							MaintenanceWindow: window, Tier3Safe: bits&1 != 0, Tier3Moderate: bits&2 != 0}
						for i, c := range classes {
							if bits&(4<<i) != 0 {
								old.Grants = append(old.Grants, by("user:1", c[0], c[1]))
							}
						}
						seen++
						acted += checkUpgrade(t, old)
					}
				}
			}
		}
	}
	if seen != 5*5*2*4*1024 || acted == 0 {
		t.Fatalf("checked %d settings, %d of them kept something", seen, acted)
	}
}

func checkUpgrade(t *testing.T, old legacy) (acts int) {
	t.Helper()
	level, kinds, _ := permission.FromLegacy(old)
	if level == permission.ActFor {
		t.Fatalf("an upgrade set the control to act: %+v", old)
	}
	settings := permission.Settings{Level: level, Kept: kinds}
	alone := old.ExecutorEnabled == nil && (old.ExecutionMode == "auto" || old.ExecutionMode == "") &&
		(old.TrustLevel == "advisory" || old.TrustLevel == "autonomous")
	moderate := alone && old.TrustLevel == "autonomous" && old.Tier3Moderate &&
		old.MaintenanceWindow == "always"
	granted := map[string]bool{}
	for _, g := range old.Grants {
		granted[g.ActionClass] = true
	}
	allowed := kept{}
	if alone && old.Tier3Safe && granted["vacuum"] && granted["analyze"] && granted["freeze"] {
		allowed["upkeep"] = "act"
	}
	if moderate && granted["index_create"] {
		allowed["index_add"] = "act"
	}
	if moderate && granted["autovacuum_tuning"] && granted["statistics"] {
		allowed["table_settings"] = "act"
	}
	for _, k := range permission.Kinds() {
		if got := settings.For(k) == permission.ActFor; got != (allowed[k] == permission.ActFor) {
			t.Fatalf("%s runs alone after the upgrade = %v: %+v", k, got, old)
		} else if got {
			acts = 1
		}
	}
	return acts
}

func TestSettings(t *testing.T) {
	s := permission.Settings{Level: "ask", Kept: kept{"index_add": "act"}}
	if s.For("index_add") != "act" || s.For("upkeep") != "ask" {
		t.Errorf("kept kinds are wrong: %+v", s)
	}
	if got := (permission.Settings{Level: "watch", Kept: s.Kept}).For("index_add"); got != "watch" {
		t.Errorf("watch only is overruled by a kept kind: %s", got)
	}
	if got := (permission.Settings{Kept: s.Kept}).For("index_add"); got != "" {
		t.Errorf("a level that was not read is overruled by a kept kind: %s", got)
	}
	if got := s.Set("ask").For("index_add"); got != "ask" {
		t.Errorf("moving the control leaves a kept kind at %s", got)
	}
}
