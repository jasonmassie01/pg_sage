package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// RUN-01 on real PostgreSQL: the start and a reload of the file leave a bad
// stored group out; the file itself still ends the start.

func TestStartupIgnoresAStoredSwitchThatWouldSendNothing(t *testing.T) {
	preserveFleetRuntimeGlobals(t)
	pool := preflightRuntimePool(t)
	storeRawOverride(t, pool, "alerting.enabled", "true")
	storeRawOverride(t, pool, "analyzer.slow_query_threshold_ms", "700")
	cfg = config.DefaultConfig()
	configController = nil
	var initErr error
	out := captureStderr(t, func() { initErr = initializeConfigController(pool) })
	if initErr != nil {
		t.Fatalf("a stored value ended the start: %v", initErr)
	}
	if cfg.Alerting.Enabled || cfg.Analyzer.SlowQueryThresholdMs != 700 {
		t.Fatalf("enabled=%v threshold=%d, want the bad group out and 700 active",
			cfg.Alerting.Enabled, cfg.Analyzer.SlowQueryThresholdMs)
	}
	skipped := configController.Desired().Config.SkippedGroups()
	if len(skipped) != 1 || skipped[0].Group != "alerting" {
		t.Fatalf("skipped = %+v, want alerting", skipped)
	}
	if n := strings.Count(out, "[ERROR]"); n != 1 || !strings.Contains(out, "alerting.routes") {
		t.Fatalf("%d ERROR lines, want one naming alerting.routes: %s", n, out)
	}
	// The rule is active on the running controller too.
	bad := configController.Desired()
	bad.Config.Alerting.Enabled = true
	if _, err := configController.Apply(
		context.Background(), bad.Generation, bad.Config); err == nil {
		t.Fatal("the running controller accepts what the start refuses")
	}
	target := configController.Desired()
	target.Config.Alerting.Enabled = true
	target.Config.Alerting.Routes = []config.AlertRoute{
		{Severity: "critical", Channels: []string{"slack"}}}
	target.Config.Alerting.SlackWebhookURL = "https://169.254.169.254/x"
	if err := configController.CheckCandidate(target.Config); err == nil {
		t.Fatal("the running controller accepts a blocked address")
	}
}

func TestReloadOfTheFileKeepsTheStoredGroupsApart(t *testing.T) {
	preserveFleetRuntimeGlobals(t)
	pool := preflightRuntimePool(t)
	storeRawOverride(t, pool, "alerting.enabled", "true")
	storeRawOverride(t, pool, "analyzer.slow_query_threshold_ms", "700")
	file := filepath.Join(t.TempDir(), "config.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"pg_sage", "--config", file}
	oldPool := globalMetaState
	t.Cleanup(func() { globalMetaState = oldPool })
	globalMetaState = &metaDBState{Pool: pool}

	write("mode: standalone\nadvisor:\n  interval_seconds: 7200\n")
	var got *config.Config
	var err error
	captureStderr(t, func() { got, err = loadConfigCandidate() })
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Alerting.Enabled || got.Analyzer.SlowQueryThresholdMs != 700 ||
		got.Advisor.IntervalSeconds != 7200 || len(got.SkippedGroups()) != 1 {
		t.Fatalf("reload = enabled %v threshold %d advisor %d skipped %v",
			got.Alerting.Enabled, got.Analyzer.SlowQueryThresholdMs,
			got.Advisor.IntervalSeconds, got.SkippedGroups())
	}
	// A route in the file makes the stored switch work again.
	write("mode: standalone\nalerting:\n  slack_webhook_url: https://hooks.slack.example.com/x\n" +
		"  routes:\n    - severity: critical\n      channels: [slack]\n")
	captureStderr(t, func() { got, err = loadConfigCandidate() })
	if err != nil || !got.Alerting.Enabled || len(got.SkippedGroups()) != 0 {
		t.Fatalf("after the file has a route: err %v, config %+v", err, got.SkippedGroups())
	}
	// The same mistake in the file is the file's.
	write("mode: standalone\nalerting:\n  enabled: true\n")
	captureStderr(t, func() { _, err = loadConfigCandidate() })
	if err == nil || !strings.Contains(err.Error(), "alerting.enabled") {
		t.Fatalf("err = %v, want a refusal naming alerting.enabled", err)
	}
}

func TestAlertingOwner_BadHoursAreTheCallersFault(t *testing.T) {
	o := newAlertingOwner()
	for name, tc := range map[string]struct {
		bad   config.AlertingConfig
		plain string
	}{
		"half":     {config.AlertingConfig{QuietHoursStart: "22:00"}, "Enter both times, or clear both."},
		"timezone": {config.AlertingConfig{Timezone: "Nowhere/City"}, "alerting.timezone"},
	} {
		_, err := o.Prepare(context.Background(),
			alertingSnapshot(config.AlertingConfig{}), alertingSnapshot(tc.bad))
		if !errors.Is(err, config.ErrInvalidCandidate) ||
			!strings.Contains(config.PlainReason(err), tc.plain) {
			t.Errorf("%s: %v, want ErrInvalidCandidate saying %q", name, err, tc.plain)
		}
	}
}
