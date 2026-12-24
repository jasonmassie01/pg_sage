package api

import (
	"slices"
	"sort"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/findingcat"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/logwatch"
	"github.com/pg-sage/sidecar/internal/provider"
)

type SourceState struct {
	Source    string     `json:"source"`
	State     string     `json:"state"`
	CheckedAt *time.Time `json:"checked_at"`
	Text      string     `json:"text"`
	Href      string     `json:"href"`
}

var sourceRank = map[string]int{"on": 1, "waiting": 2, "off": 3, "cannot": 4}

type checkEvidence struct {
	cfg         *config.Config
	status      *fleet.InstanceStatus
	attested    []analyzer.Coverage
	unavailable bool
	model       bool
}

// SourceStates only uses in-memory observations from the caller's own fleet
// view. An issue list must not cause new database reads or wake idle hosts.
func SourceStates(mgr *fleet.DatabaseManager, database, filter string,
	failures ...casesUnavailable) []SourceState {
	out := []SourceState{}
	if mgr == nil || mgr.Config() == nil {
		return out
	}
	config.RLockForHotReload()
	cfg := config.Clone(mgr.Config())
	config.RUnlockForHotReload()
	instances := mgr.Instances()
	perDB := mgr.InstanceConfigs()
	names := sourceDatabaseNames(instances, database)
	down := map[string]bool{}
	for _, d := range failures {
		down[d.Database] = true
	}
	states := map[string]SourceState{}
	sources := findingcat.Subsystems()
	if filter != "" {
		sources = []string{filter}
	}
	for _, name := range names {
		inst := instances[name]
		if inst == nil {
			continue
		}
		status := inst.SnapshotStatus()
		db := perDB[name]
		model := cfg.LLM.Ready() && (db.LLMEnabled == nil || *db.LLMEnabled)
		ev := checkEvidence{cfg, status, inst.Analyzer.SourceCoverage(),
			down[name] || !status.Connected, model}
		for _, source := range sources {
			state := ev.source(source, filter != "")
			if sourceRank[state.State] <= sourceRank[states[source].State] {
				continue
			}
			if len(names) > 1 && state.Text != "" {
				state.Text = name + " — " + state.Text
			}
			states[source] = state
		}
	}
	for _, key := range sources {
		if state, ok := states[key]; ok {
			out = append(out, state)
		}
	}
	return out
}

func (ev checkEvidence) source(key string, requested bool) SourceState {
	c, s := ev.cfg, ev.status
	if reason := ev.absent(key); reason != "" {
		if !requested {
			return SourceState{}
		}
		return SourceState{Source: key, State: "off", Text: reason, Href: "#/settings"}
	}
	state := SourceState{Source: key, State: "waiting"}
	if !s.AnalyzerLastRun.IsZero() {
		state.State = "on"
		state.CheckedAt = &s.AnalyzerLastRun
	}
	switch key {
	case "migration", "schema_lint":
		state = ev.producer(key)
	case "incident":
		if !c.RCA.Enabled || s.LogSource.State == logwatch.SourceDisabled {
			state.State = "off"
		}
		if s.LogSource.State == logwatch.SourceUnavailable {
			state.State = "cannot"
			state.Text = "pg_sage cannot read the server log."
			state.CheckedAt = s.LogSource.LastLineAt
		}
	case "forecaster":
		if !c.Forecaster.Enabled {
			state.State = "off"
		}
	case "advisor":
		if !c.Advisor.Enabled {
			state.State = "off"
		}
	case "optimizer":
		if !c.LLM.Optimizer.Enabled {
			state.State = "off"
		}
	}
	if ev.unavailable && state.State != "off" {
		state.State = "cannot"
		state.Text = "pg_sage cannot read this database."
	}
	return explainSource(state)
}

func (ev checkEvidence) absent(key string) string {
	switch key {
	case "advisor", "optimizer", "tuning", "query_tuning":
		if !ev.model {
			return "No AI model is connected."
		}
	case "custom":
		if len(ev.cfg.Checks) == 0 {
			return "You have not written any checks."
		}
	case "cloud":
		if !provider.IsManaged(ev.status.Platform) {
			return "This is not a managed service."
		}
	}
	return ""
}

func (ev checkEvidence) producer(key string) SourceState {
	c := ev.cfg
	s := SourceState{Source: key}
	if key == "migration" && (!c.Migration.Enabled || !c.Migration.ActivityPolling) ||
		key == "schema_lint" && (!c.SchemaLint.Enabled || slices.Contains(c.SchemaLint.DisabledRules, "no_row_key") ||
			slices.Contains(c.Analyzer.DisabledRules, "no_row_key")) {
		s.State = "off"
		return s
	}
	for _, cov := range ev.attested {
		if cov.Producer != key {
			continue
		}
		state := map[string]string{"": "waiting", analyzer.CoverageDisabled: "off",
			analyzer.CoverageSuccess: "on", analyzer.CoverageFailed: "cannot"}[cov.State]
		if sourceRank[state] > sourceRank[s.State] {
			s.State = state
			s.CheckedAt = nil
			if !cov.At.IsZero() {
				s.CheckedAt = &cov.At
			}
		}
	}
	if s.State == "" {
		s.State = "waiting"
	}
	return s
}

func explainSource(s SourceState) SourceState {
	label := map[string]string{"schema_lint": "Table design checks", "migration": "Checks of running migrations",
		"forecaster": "Forecasts", "incident": "Incident checks", "governance": "Access checks",
		"cloud": "Checks at your host", "custom": "Checks you wrote"}[s.Source]
	if label == "" {
		label = "Core checks"
	}
	switch s.Source {
	case "advisor", "optimizer", "tuning", "query_tuning":
		label = "Ideas from the AI model"
	}
	switch s.State {
	case "off":
		s.Text = label + " are off."
		s.Href = "#/settings"
	case "waiting":
		s.Text = label + " have not finished yet."
	case "cannot":
		if s.Text == "" {
			s.Text = label + " failed on the last check."
		}
		s.Href = "#/setup"
	}
	return s
}

func sourceDatabaseNames(
	instances map[string]*fleet.DatabaseInstance, database string,
) []string {
	names := []string{}
	for name := range instances {
		if database == "" || database == "all" || name == database {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
