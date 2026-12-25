package config

import (
	"fmt"
	"testing"
)

// Validation is pure. Runtime ownership and SQL integration are exercised at startup.
func TestDeepReviewBudgets(t *testing.T) {
	c := DefaultConfig().Review
	d := c.DeepReview
	if d.Enabled || !d.DiscoveryEnabled || d.MaxTokens != 100000 || d.MaxToolCalls != 20 ||
		d.MaxSteps != 12 || d.MaxSeconds != 300 || d.MaxDays != 14 || d.ScheduleDays != 7 ||
		d.MaxActive != 1 || c.validate() != nil {
		t.Fatalf("defaults: %+v", d)
	}
	for _, bad := range []func(*DeepReviewConfig){
		func(x *DeepReviewConfig) { x.MaxTokens = 0 },
		func(x *DeepReviewConfig) { x.MaxToolCalls = -1 },
		func(x *DeepReviewConfig) { x.MaxSteps = 0 },
		func(x *DeepReviewConfig) { x.MaxDays = 0 },
		func(x *DeepReviewConfig) { x.MaxSeconds = 3601 },
		func(x *DeepReviewConfig) { x.MaxActive = 2 },
		func(x *DeepReviewConfig) { x.HistoryProfile = "public" },
		func(x *DeepReviewConfig) { x.LiveProfile = "" },
	} {
		c.DeepReview = d
		bad(&c.DeepReview)
		if c.validate() == nil {
			t.Fatalf("unbounded or invalid: %+v", c.DeepReview)
		}
	}
}

// Pure configuration. Runtime, API and database tests own concurrency and state.
func TestDeepReviewAuthorityIsOptIn(t *testing.T) {
	r := DefaultConfig().Review
	if r.ProposalsAllowed() || r.DeepReview.ProposalsEnabled || r.DeepReview.CloneExperiments {
		t.Fatal("defaults must neither propose nor start clone experiments")
	}
	for mask := 0; mask < 16; mask++ {
		r.Enabled = mask&1 != 0
		r.DeepReview.Enabled = mask&2 != 0
		r.DeepReview.DiscoveryEnabled = mask&4 != 0
		r.DeepReview.ProposalsEnabled = mask&8 != 0
		if r.ProposalsAllowed() != (mask == 15) {
			t.Fatalf("wrong proposal authority for settings mask %d", mask)
		}
	}
	r.DeepReview.DiscoveryEnabled = false
	if r.validate() == nil {
		t.Fatal("proposal without discovery accepted")
	}
	r.DeepReview.ProposalsEnabled = false
	r.DeepReview.CloneExperiments = true
	if r.ProposalsAllowed() || r.validate() != nil {
		t.Fatal("clone-only analysis must never grant proposal authority")
	}
}

// Each bounded limit names its key, its range and the value it got, so a
// refused startup says what to change.
func TestDeepReviewValidateNamesKey(t *testing.T) {
	for _, tc := range []struct {
		key    string
		lo, hi int
		set    func(*DeepReviewConfig, int)
	}{
		{"schedule_days", 1, 365, func(d *DeepReviewConfig, v int) { d.ScheduleDays = v }},
		{"max_steps_per_episode", 1, 64, func(d *DeepReviewConfig, v int) { d.MaxSteps = v }},
		{"max_tool_calls_per_episode", 1, 100,
			func(d *DeepReviewConfig, v int) { d.MaxToolCalls = v }},
		{"max_episode_seconds", 1, 3600, func(d *DeepReviewConfig, v int) { d.MaxSeconds = v }},
		{"max_tokens_per_episode", 1, 1000000,
			func(d *DeepReviewConfig, v int) { d.MaxTokens = v }},
		{"max_investigation_age_days", 1, 90, func(d *DeepReviewConfig, v int) { d.MaxDays = v }},
	} {
		for _, v := range []int{tc.lo - 1, tc.hi + 1} {
			d := defaultDeepReview()
			tc.set(&d, v)
			err := d.validate()
			want := fmt.Sprintf("review.deep_review.%s must be %d-%d, got %d",
				tc.key, tc.lo, tc.hi, v)
			if err == nil || err.Error() != want {
				t.Errorf("%s=%d: err = %v, want %q", tc.key, v, err, want)
			}
		}
		for _, v := range []int{tc.lo, tc.hi} {
			d := defaultDeepReview()
			tc.set(&d, v)
			if err := d.validate(); err != nil {
				t.Errorf("%s=%d at its bound: %v", tc.key, v, err)
			}
		}
	}
	d := defaultDeepReview()
	d.MaxActive = 2
	want := "review.deep_review.max_active_investigations_per_database must be 1, got 2"
	if err := d.validate(); err == nil || err.Error() != want {
		t.Errorf("max active: err = %v, want %q", err, want)
	}
}
