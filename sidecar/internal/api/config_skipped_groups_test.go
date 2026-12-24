package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

// RUN-01: a stored setting that breaks the whole is left out with its group
// and named, instead of ending the start. No concurrency tests here: the
// replay works on its own copies.

func startCheck(c *config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return c.ValidateAlerting()
}

func row(key, value string) store.ConfigOverride {
	return store.ConfigOverride{Key: key, Value: value}
}

func groupsOf(skipped []config.SkippedGroup) []string {
	out := []string{}
	for _, s := range skipped {
		out = append(out, s.Group)
	}
	return out
}

func TestReplayValidOverrides(t *testing.T) {
	alerts, slow := row("alerting.enabled", "true"), row("analyzer.slow_query_threshold_ms", "700")
	clone := row("clone.provider", "dle") // needs clone.dle_endpoint
	for _, tc := range []struct {
		name string
		rows []store.ConfigOverride
		want []string
	}{
		{"nothing stored", nil, []string{}},
		{"all valid", []store.ConfigOverride{slow}, []string{}},
		{"one group at fault", []store.ConfigOverride{alerts, slow}, []string{"alerting"}},
		{"two groups at fault", []store.ConfigOverride{slow, clone, alerts},
			[]string{"alerting", "clone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := config.DefaultConfig()
			skipped, err := ReplayValidOverrides(candidate, tc.rows, startCheck, nil)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if got := groupsOf(skipped); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("skipped %v, want %v", got, tc.want)
			}
			if err := startCheck(candidate); err != nil {
				t.Fatalf("the result does not start: %v", err)
			}
			if got := groupsOf(candidate.SkippedGroups()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the config carries %v, want %v", got, tc.want)
			}
			if candidate.Alerting.Enabled || candidate.Clone.Provider == "dle" {
				t.Fatal("a skipped group is active")
			}
			stored := 500
			for _, r := range tc.rows {
				if r.Key == slow.Key {
					stored = 700
				}
			}
			if got := candidate.Analyzer.SlowQueryThresholdMs; stored == 700 && got != 700 {
				t.Fatalf("slow query threshold = %d, want the valid stored 700", got)
			}
		})
	}
}

func TestReplayValidOverridesReportsReasonAndKeys(t *testing.T) {
	candidate := config.DefaultConfig()
	skipped, err := ReplayValidOverrides(candidate, []store.ConfigOverride{
		row("alerting.enabled", "true"), row("alerting.cooldown_minutes", "30"),
	}, startCheck, nil)
	if err != nil || len(skipped) != 1 {
		t.Fatalf("skipped %+v, err %v", skipped, err)
	}
	s := skipped[0]
	if s.Reason != "Alerts: no channel is chosen, so nothing would be sent." ||
		!strings.Contains(s.Detail, "alerting.routes") ||
		!reflect.DeepEqual(s.Keys, []string{"alerting.cooldown_minutes", "alerting.enabled"}) {
		t.Fatalf("skipped = %+v", s)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "alerting.routes") {
		t.Fatalf("the technical detail reaches the page: %s", raw)
	}
}

// The file's own fault still ends the start, also with rows present.
func TestReplayValidOverridesKeepsTheFilesError(t *testing.T) {
	file := config.DefaultConfig()
	file.Alerting.Enabled = true
	file.Alerting.Routes = []config.AlertRoute{{Severity: "critical", Channels: []string{"slack"}}}
	bad := config.Clone(file)
	_, err := ReplayValidOverrides(bad, []store.ConfigOverride{
		row("analyzer.slow_query_threshold_ms", "700"), row("clone.provider", "dle"),
	}, startCheck, nil)
	if err == nil || !strings.Contains(err.Error(), "alerting.slack_webhook_url") {
		t.Fatalf("err = %v, want the file's missing Slack URL", err)
	}
	// A stored address completes the file; a second bad group is left out.
	good := config.Clone(file)
	skipped, err := ReplayValidOverrides(good, []store.ConfigOverride{
		row("alerting.slack_webhook_url", "https://hooks.slack.example.com/x"),
		row("clone.provider", "dle"), row("advisor.interval_seconds", "3600"),
	}, startCheck, nil)
	if err != nil || !reflect.DeepEqual(groupsOf(skipped), []string{"clone"}) {
		t.Fatalf("skipped %v, err %v; want only clone", groupsOf(skipped), err)
	}
	if !good.Alerting.Enabled || !good.Alerting.HasUsableRoute() {
		t.Fatal("the stored address was lost")
	}
}

func TestProblemWritesTheAgreedShape(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPut, "/api/v1/config/global", nil)
	problem(w, r, "setting_invalid", map[string]string{
		"why": "Enter both times, or clear both."}, errors.New("secret cause"))
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || w.Header().Get("Content-Type") != "application/json" ||
		body["code"] != "setting_invalid" ||
		body["error"] != "This setting does not work: Enter both times, or clear both." ||
		body["fix"] != "Change it, then press Save again." {
		t.Fatalf("%d %v", w.Code, body)
	}
	if !regexp.MustCompile(`^[0-9a-f]{6}$`).MatchString(body["ref"]) {
		t.Fatalf("ref = %q", body["ref"])
	}
	if strings.Contains(w.Body.String(), "secret cause") {
		t.Fatal("the cause was sent")
	}
	unknown := httptest.NewRecorder()
	problem(unknown, r, "no_such_code", nil, errors.New("secret cause"))
	if unknown.Code != 500 || strings.Contains(unknown.Body.String(), "secret") {
		t.Fatalf("unknown code: %d %s", unknown.Code, unknown.Body.String())
	}
}

func TestInvalidSettingIsRefusedOnSaveInPlainWords(t *testing.T) {
	controller := config.NewConfigController(config.DefaultConfig(), nil)
	controller.SetCandidateCheck(func(c *config.Config) error { return c.ValidateAlerting() })
	w := doRequestWithUser(configGlobalPutHandler(store.NewConfigStore(nil), controller),
		http.MethodPut, "/api/v1/config/global",
		`{"alerting.enabled":true,"expected_generation":1}`,
		&auth.User{ID: 1, Role: auth.RoleAdmin})
	body := w.Body.String()
	if w.Code != 400 || !strings.Contains(body, `"code":"setting_invalid"`) ||
		!strings.Contains(body, "Alerts: no channel is chosen, so nothing would be sent.") {
		t.Fatalf("%d %s", w.Code, body)
	}
}

type refusingOwner struct{ err error }

func (refusingOwner) Name() string { return config.AlertingOwner }
func (o refusingOwner) Prepare(
	_ context.Context, _, _ config.ConfigSnapshot,
) (config.PreparedReconfiguration, error) {
	return nil, o.err
}

// An owner that refuses the value is a 400; one whose store fails stays a 500.
func TestOwnerRefusalStatus(t *testing.T) {
	quiet := config.AlertingConfig{QuietHoursStart: "22:00"}
	for _, tc := range []struct {
		err  error
		code int
		text string
	}{
		{fmt.Errorf("%w: %w", config.ErrInvalidCandidate, quiet.ValidateSchedule()), 400,
			"Enter both times, or clear both."},
		{errors.New("connection refused"), 500, "internal error"},
	} {
		controller := config.NewConfigController(config.DefaultConfig(), nil,
			refusingOwner{err: tc.err})
		w := doRequestWithUser(configGlobalPutHandler(store.NewConfigStore(nil), controller),
			http.MethodPut, "/api/v1/config/global",
			`{"alerting.quiet_hours_start":"22:00","expected_generation":1}`,
			&auth.User{ID: 1, Role: auth.RoleAdmin})
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) {
			t.Errorf("%v -> %d %s, want %d %q", tc.err, w.Code, w.Body.String(), tc.code, tc.text)
		}
	}
}

func TestReplayRequiresCandidateAndValidation(t *testing.T) {
	if _, err := ReplayValidOverrides(nil, nil, startCheck, nil); err == nil ||
		!strings.Contains(err.Error(), "config") {
		t.Fatalf("missing config: %v", err)
	}
	base := config.DefaultConfig()
	rows := []store.ConfigOverride{row("alerting.enabled", "true")}
	if _, err := ReplayValidOverrides(base, rows, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "validation") || base.Alerting.Enabled {
		t.Fatalf("missing validator: %v, enabled=%t", err, base.Alerting.Enabled)
	}
}
