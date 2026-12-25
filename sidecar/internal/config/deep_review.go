package config

import (
	"errors"
	"fmt"
)

// DeepReviewConfig limits one database's read-only investigation. Budgets
// are reserved before a call and carried through retries and leader changes.
type DeepReviewConfig struct {
	Enabled          bool   `yaml:"enabled" doc:"Investigate after grading. Default off."`
	DiscoveryEnabled bool   `yaml:"discovery_enabled" doc:"Check rollups without candidates."`
	ProposalsEnabled bool   `yaml:"proposals_enabled" doc:"Queue index plans for human approval."`
	CloneExperiments bool   `yaml:"clone_experiments" doc:"Test statistics on priced clones."`
	ScheduleDays     int    `yaml:"schedule_days" doc:"Calendar interval in days for Deep Review."`
	MaxActive        int    `yaml:"max_active_investigations_per_database" doc:"One active review/DB."`
	MaxSteps         int    `yaml:"max_steps_per_episode" doc:"Bound model turns per investigation."`
	MaxToolCalls     int    `yaml:"max_tool_calls_per_episode" doc:"Bound reads across resumptions."`
	MaxSeconds       int    `yaml:"max_episode_seconds" doc:"Time limit in seconds."`
	MaxTokens        int    `yaml:"max_tokens_per_episode" doc:"Maximum reserved model tokens."`
	MaxDays          int    `yaml:"max_investigation_age_days" doc:"Expiry limit in days."`
	HistoryProfile   string `yaml:"history_profile" doc:"Approved historical telemetry reader."`
	LiveProfile      string `yaml:"live_profile" doc:"Bounded read-only catalog reader."`
}

func defaultDeepReview() DeepReviewConfig {
	return DeepReviewConfig{DiscoveryEnabled: true, ScheduleDays: 7, MaxActive: 1,
		MaxSteps: 12, MaxToolCalls: 20, MaxSeconds: 300, MaxTokens: 100000, MaxDays: 14,
		HistoryProfile: "review_telemetry_v1", LiveProfile: "review_catalog_v1"}
}

func (d DeepReviewConfig) validate() error {
	if d.ProposalsEnabled && !d.DiscoveryEnabled {
		return errors.New("review.deep_review.proposals_enabled requires discovery_enabled")
	}
	if d.MaxActive != 1 {
		return fmt.Errorf("review.deep_review.max_active_investigations_per_database "+
			"must be 1, got %d", d.MaxActive)
	}
	for _, l := range []struct {
		key       string
		v, lo, hi int
	}{
		{"schedule_days", d.ScheduleDays, 1, 365},
		{"max_steps_per_episode", d.MaxSteps, 1, 64},
		{"max_tool_calls_per_episode", d.MaxToolCalls, 1, 100},
		{"max_episode_seconds", d.MaxSeconds, 1, 3600},
		{"max_tokens_per_episode", d.MaxTokens, 1, 1000000},
		{"max_investigation_age_days", d.MaxDays, 1, 90},
	} {
		if l.v < l.lo || l.v > l.hi {
			return fmt.Errorf("review.deep_review.%s must be %d-%d, got %d",
				l.key, l.lo, l.hi, l.v)
		}
	}
	if d.HistoryProfile != "review_telemetry_v1" || d.LiveProfile != "review_catalog_v1" {
		return errors.New("review.deep_review needs review_telemetry_v1 and review_catalog_v1")
	}
	return nil
}

// ProposalsAllowed never grants execution authority.
func (r ReviewConfig) ProposalsAllowed() bool {
	d := r.DeepReview
	return r.Enabled && d.Enabled && d.DiscoveryEnabled && d.ProposalsEnabled
}
