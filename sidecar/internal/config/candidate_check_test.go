package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// RUN-01: the controller refuses on save what the start would refuse, and a
// refusal has a plain sentence beside the text that names the key.

func enabledWithoutRoutes() *Config {
	c := DefaultConfig()
	c.Alerting.Enabled = true
	return c
}

func alertingCheck(c *Config) error { return c.ValidateAlerting() }

func TestCandidateCheckRefusesOnApplyAndOnResync(t *testing.T) {
	controller := NewConfigController(DefaultConfig(), nil)
	controller.SetCandidateCheck(alertingCheck)
	persisted := 0
	_, err := controller.ApplyWithPersistence(context.Background(), 1, enabledWithoutRoutes(),
		func(context.Context, ConfigSnapshot) error { persisted++; return nil })
	if !errors.Is(err, ErrInvalidCandidate) || !strings.Contains(err.Error(), "alerting.routes") {
		t.Fatalf("apply = %v, want ErrInvalidCandidate naming alerting.routes", err)
	}
	if persisted != 0 || controller.Desired().Generation != 1 {
		t.Fatalf("persisted %d times, generation %d; want nothing stored",
			persisted, controller.Desired().Generation)
	}
	_, adopted, err := controller.Resync(context.Background(), 9, enabledWithoutRoutes())
	if !errors.Is(err, ErrInvalidCandidate) || adopted {
		t.Fatalf("resync = adopted %v, %v; want a refusal", adopted, err)
	}
	// Removing the check removes the refusal; the field checks stay.
	controller.SetCandidateCheck(nil)
	if err := controller.CheckCandidate(enabledWithoutRoutes()); err != nil {
		t.Fatalf("without a check: %v", err)
	}
	broken := DefaultConfig()
	broken.Collector.IntervalSeconds = 0
	if err := controller.CheckCandidate(broken); err == nil {
		t.Fatal("the field checks were lost with the extra check")
	}
	if err := controller.CheckCandidate(nil); err == nil {
		t.Fatal("a nil candidate passed")
	}
}

func TestCandidateCheckConcurrentReplaceAndApply(t *testing.T) {
	controller := NewConfigController(DefaultConfig(), nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); controller.SetCandidateCheck(alertingCheck) }()
		go func() { defer wg.Done(); _ = controller.CheckCandidate(DefaultConfig()) }()
	}
	wg.Wait()
	if err := controller.CheckCandidate(enabledWithoutRoutes()); err == nil {
		t.Fatal("the check is not installed")
	}
}

func TestPlainReason(t *testing.T) {
	quiet := DefaultConfig().Alerting
	quiet.QuietHoursStart = "22:00"
	late := quiet
	late.QuietHoursStart, late.QuietHoursEnd = "25:00", "06:00"
	slack := enabledWithoutRoutes()
	slack.Alerting.Routes = []AlertRoute{{Severity: "critical", Channels: []string{"slack"}}}
	for _, tc := range []struct {
		name        string
		err         error
		plain, tech string
	}{
		{"no routes", enabledWithoutRoutes().ValidateAlerting(),
			"Alerts: no channel is chosen, so nothing would be sent.", "alerting.routes"},
		{"half a window", quiet.ValidateSchedule(),
			"Enter both times, or clear both.", "alerting.quiet_hours_start"},
		{"not a time", late.ValidateSchedule(),
			"Quiet hours: write each time as hours and minutes, like 22:00.",
			"alerting.quiet_hours_start"},
		{"slack without address", slack.ValidateAlerting(),
			"Alerts: the Slack address is missing.", "alerting.slack_webhook_url"},
	} {
		if tc.err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		wrapped := fmt.Errorf("prepare: %w: %w", ErrInvalidCandidate, tc.err)
		if got := PlainReason(wrapped); got != tc.plain {
			t.Errorf("%s: plain = %q, want %q", tc.name, got, tc.plain)
		}
		if !strings.Contains(wrapped.Error(), tc.tech) {
			t.Errorf("%s: %q does not name %s", tc.name, wrapped, tc.tech)
		}
	}
	// Without a plain sentence the rule itself is shown, not our wrapping.
	bare := fmt.Errorf("%w: %w", ErrInvalidCandidate, errors.New("a.b must be positive"))
	if got := PlainReason(bare); got != "a.b must be positive" {
		t.Errorf("plain = %q, want the rule alone", got)
	}
	if got := PlainReason(nil); got != "" {
		t.Errorf("plain of nil = %q", got)
	}
}

func TestSkippedGroupsFollowTheConfigAndAreCopied(t *testing.T) {
	c := DefaultConfig()
	if c.SkippedGroups() != nil {
		t.Fatal("a fresh config skips nothing")
	}
	in := []SkippedGroup{{Group: "alerting", Reason: "r", Keys: []string{"alerting.enabled"}}}
	c.SetSkippedGroups(in)
	in[0].Group = "changed"
	in[0].Keys[0] = "changed"
	clone := Clone(c)
	got := clone.SkippedGroups()
	if len(got) != 1 || got[0].Group != "alerting" || got[0].Keys[0] != "alerting.enabled" {
		t.Fatalf("clone skips %+v", got)
	}
	got[0].Group = "x"
	got[0].Keys[0] = "y"
	stored := c.SkippedGroups()[0]
	if stored.Group != "alerting" || stored.Keys[0] != "alerting.enabled" {
		t.Fatal("a caller changed the stored list")
	}
	var none *Config
	none.SetSkippedGroups(in) // a nil config must not panic
	if none.SkippedGroups() != nil {
		t.Fatal("nil config skips something")
	}
}
