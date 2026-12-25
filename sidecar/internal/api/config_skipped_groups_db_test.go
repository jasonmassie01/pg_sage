package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

// RUN-01 on real PostgreSQL: what is stored, what the page is told and how a
// person gets rid of an ignored setting.

func skippedController(
	t *testing.T, cs *store.ConfigStore,
) *config.ConfigController {
	t.Helper()
	base := config.DefaultConfig()
	rows, err := cs.GetOverrides(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayValidOverrides(base, rows, startCheck, nil); err != nil {
		t.Fatal(err)
	}
	generation, err := cs.GetGeneration(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	controller := config.NewConfigControllerAtGeneration(base, generation, nil)
	controller.SetCandidateCheck(func(c *config.Config) error { return c.ValidateAlerting() })
	return controller
}

func storeAlertingSwitch(t *testing.T) *store.ConfigStore {
	t.Helper()
	pool, ctx := phase2RequireDB(t)
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM sage.config WHERE database_id IS NULL
			AND (key LIKE 'alerting.%' OR key = '__pg_sage_config_generation')`)
	}
	clean()
	t.Cleanup(clean)
	if _, err := pool.Exec(ctx, `INSERT INTO sage.config (key, value, database_id)
		VALUES ('alerting.enabled', 'true', NULL)`); err != nil {
		t.Fatal(err)
	}
	return store.NewConfigStore(pool)
}

func storedAlerting(t *testing.T, cs *store.ConfigStore) map[string]string {
	t.Helper()
	rows, err := cs.GetOverrides(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if strings.HasPrefix(r.Key, "alerting.") {
			out[r.Key] = r.Value
		}
	}
	return out
}

func TestSkippedGroupIsShownAndCanBeRemoved(t *testing.T) {
	cs := storeAlertingSwitch(t)
	controller, user := skippedController(t, cs), maskingAdmin(t)
	body := getGlobalConfig(t, controller, cs, user)
	skipped, ok := body["skipped"].([]any)
	if !ok || len(skipped) != 1 {
		t.Fatalf("skipped = %v, want one group", body["skipped"])
	}
	first := skipped[0].(map[string]any)
	if first["group"] != "alerting" ||
		first["reason"] != "Alerts: no channel is chosen, so nothing would be sent." {
		t.Fatalf("skipped = %v", first)
	}
	// The field shows what is in force, and still that a value is stored.
	entry := body["config"].(map[string]any)["alerting.enabled"].(map[string]any)
	if entry["value"] != false || entry["source"] != "override" || entry["skipped"] != true {
		t.Fatalf("alerting.enabled = %v, want false in force, stored and skipped", entry)
	}

	base := staticConfigBase(config.DefaultConfig())
	w := doRequestWithPathValue(t, configGlobalDeleteHandler(cs, base, controller),
		"/api/v1/config/global/alerting.enabled?expected_generation="+
			genOf(controller), "key", "alerting.enabled", user)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body.String())
	}
	if got := controller.Desired().Config.SkippedGroups(); len(got) != 0 {
		t.Fatalf("still skipped after the removal: %+v", got)
	}
	if got := getGlobalConfig(t, controller, cs, user)["skipped"].([]any); len(got) != 0 {
		t.Fatalf("GET still lists %v", got)
	}
}

// Deleting an unrelated key must not be blocked by the ignored group.
func TestDeleteOfAnotherKeyKeepsTheGroupSkipped(t *testing.T) {
	cs := storeAlertingSwitch(t)
	controller, user := skippedController(t, cs), maskingAdmin(t)
	base := staticConfigBase(config.DefaultConfig())
	w := doRequestWithPathValue(t, configGlobalDeleteHandler(cs, base, controller),
		"/api/v1/config/global/advisor.interval_seconds?expected_generation="+
			genOf(controller), "key", "advisor.interval_seconds", user)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body.String())
	}
	if got := groupsOf(controller.Desired().Config.SkippedGroups()); len(got) != 1 {
		t.Fatalf("skipped = %v, want alerting kept", got)
	}
}

// A write into an ignored group is judged together with its stored rows,
// because the next start reads them together.
func TestWriteIntoASkippedGroupIsJudgedAsTheNextStartWill(t *testing.T) {
	cs := storeAlertingSwitch(t)
	controller, user := skippedController(t, cs), maskingAdmin(t)
	put := func(fields string) (int, string) {
		w := doRequestWithUser(configGlobalPutHandler(cs, controller), http.MethodPut,
			"/api/v1/config/global",
			`{"expected_generation":`+genOf(controller)+`,`+fields+`}`, user)
		return w.Code, w.Body.String()
	}
	if code, body := put(`"alerting.cooldown_minutes":"30"`); code != 400 ||
		!strings.Contains(body, "no channel is chosen") {
		t.Fatalf("cooldown beside the broken switch = %d %s, want 400", code, body)
	}
	if got := storedAlerting(t, cs); len(got) != 1 {
		t.Fatalf("stored %v after a refusal, want only the old switch", got)
	}
	// Another group is not affected.
	if code, body := put(`"analyzer.slow_query_threshold_ms":"700"`); code != 200 {
		t.Fatalf("unrelated write = %d %s", code, body)
	}
	if got := groupsOf(controller.Desired().Config.SkippedGroups()); len(got) != 1 {
		t.Fatalf("an unrelated write forgot the ignored group: %v", got)
	}
	code, body := put(`"alerting.enabled":false,"alerting.cooldown_minutes":"30"`)
	if code != 200 {
		t.Fatalf("repairing write = %d %s", code, body)
	}
	desired := controller.Desired().Config
	if len(desired.SkippedGroups()) != 0 || desired.Alerting.CooldownMinutes != 30 {
		t.Fatalf("after the repair: skipped %v cooldown %d",
			desired.SkippedGroups(), desired.Alerting.CooldownMinutes)
	}
	if got := storedAlerting(t, cs); got["alerting.enabled"] != "false" || len(got) != 2 {
		t.Fatalf("stored %v, want the switch off and the cooldown", got)
	}
}

// The file's Slack route needs the stored address: removing it would leave a
// file that cannot start, so it is refused in plain words.
func TestDeleteOfAnAddressTheFileNeedsIsRefused(t *testing.T) {
	cs := storeAlertingSwitch(t)
	user := maskingAdmin(t)
	file := config.DefaultConfig()
	file.Alerting.Enabled = true
	file.Alerting.Routes = []config.AlertRoute{{Severity: "critical", Channels: []string{"slack"}}}
	controller := config.NewConfigController(file, nil)
	controller.SetCandidateCheck(func(c *config.Config) error { return c.ValidateAlerting() })
	w := doRequestWithPathValue(t, configGlobalDeleteHandler(cs, staticConfigBase(file), controller),
		"/api/v1/config/global/alerting.slack_webhook_url?expected_generation=1",
		"key", "alerting.slack_webhook_url", user)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "the Slack address is missing") {
		t.Fatalf("DELETE = %d %s, want 400 in plain words", w.Code, w.Body.String())
	}
}

// A delete that would break a working group is refused, not answered by
// switching the group off.
func TestDeleteThatBreaksAWorkingGroupIsRefused(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	cs, user := store.NewConfigStore(pool), maskingAdmin(t)
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM sage.config WHERE database_id IS NULL
			AND (key LIKE 'clone.%' OR key = '__pg_sage_config_generation')`)
	}
	clean()
	t.Cleanup(clean)
	if _, err := pool.Exec(ctx, `INSERT INTO sage.config (key, value, database_id) VALUES
		('clone.provider', 'dle', NULL),
		('clone.dle_endpoint', 'https://dle.example.com', NULL)`); err != nil {
		t.Fatal(err)
	}
	controller := skippedController(t, cs)
	if got := controller.Desired().Config; got.Clone.Provider != "dle" {
		t.Fatalf("fixture: provider %q, skipped %v", got.Clone.Provider, got.SkippedGroups())
	}
	w := doRequestWithPathValue(t, configGlobalDeleteHandler(cs,
		staticConfigBase(config.DefaultConfig()), controller),
		"/api/v1/config/global/clone.dle_endpoint?expected_generation="+genOf(controller),
		"key", "clone.dle_endpoint", user)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "setting_invalid") ||
		!strings.Contains(w.Body.String(), "clone.dle_endpoint") {
		t.Fatalf("DELETE = %d %s, want 400 naming the key", w.Code, w.Body.String())
	}
	if got := controller.Desired().Config.Clone.Provider; got != "dle" {
		t.Fatalf("provider = %q after a refused delete", got)
	}
}

// Another replica's resync takes the valid groups and skips the bad one.
func TestDurableCandidateSkipsTheBadGroup(t *testing.T) {
	cs := storeAlertingSwitch(t)
	source := GlobalDurableSource{Store: cs, Check: startCheck,
		Base: staticConfigBase(config.DefaultConfig())}
	candidate, err := source.DurableCandidate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Alerting.Enabled || len(candidate.SkippedGroups()) != 1 {
		t.Fatalf("enabled=%v skipped=%v", candidate.Alerting.Enabled, candidate.SkippedGroups())
	}
}

func genOf(c *config.ConfigController) string {
	return strconv.FormatUint(c.Desired().Generation, 10)
}

func doRequestWithPathValue(
	t *testing.T, h http.HandlerFunc, target, name, value string, user *auth.User,
) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodDelete, target, nil)
	r.SetPathValue(name, value)
	w := httptest.NewRecorder()
	h(w, withUser(r, user))
	return w
}

func TestRefusedAlertingSwitchKeepsTheStoredRevision(t *testing.T) {
	cs := storeAlertingSwitch(t)
	if err := cs.DeleteOverride(t.Context(), "alerting.enabled", 0); err != nil {
		t.Fatal(err)
	}
	controller, user := skippedController(t, cs), maskingAdmin(t)
	before := genOf(controller)
	w := doRequestWithUser(configGlobalPutHandler(cs, controller), http.MethodPut,
		"/api/v1/config/global",
		`{"expected_generation":`+before+`,"alerting.enabled":true}`, user)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"setting_invalid"`) {
		t.Fatalf("invalid switch: %d %s", w.Code, w.Body.String())
	}
	if after := genOf(skippedController(t, cs)); before != after || genOf(controller) != before {
		t.Fatalf("refused save changed revision from %s to %s", before, after)
	}
	if keys := storedAlerting(t, cs); len(keys) != 0 {
		t.Fatal("invalid switch was stored")
	}
}
