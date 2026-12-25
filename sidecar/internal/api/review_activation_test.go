package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

const (
	firstURL           = "/api/v1/databases/orders/review/first"
	activationGradeURL = "/api/v1/databases/orders/review/grade"
)

func activationMux(pool *pgxpool.Pool, cfg *config.Config, stopped bool) http.Handler {
	mgr := fleet.NewManager(cfg)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool, Stopped: stopped,
		Config: config.DatabaseConfig{Name: "orders", TrustLevel: "observation"},
		Status: &fleet.InstanceStatus{Connected: pool != nil}})
	mux := http.NewServeMux()
	registerReviewRoutes(mux, mgr)
	return mux
}

func firstConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.ModelPass = "off"
	return cfg
}

func readActivation(t *testing.T, h http.Handler, user *auth.User) reviewActivation {
	t.Helper()
	w := readGet(h, activationGradeURL, user)
	var body struct {
		Activation *reviewActivation `json:"activation"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Activation == nil {
		t.Fatalf("activation = %d %s", w.Code, w.Body)
	}
	return *body.Activation
}

func TestReviewActivationDB_DefaultsAndModes(t *testing.T) {
	pool := auditPool(t, "first_modes")
	cfg := config.DefaultConfig()
	requireMode := func(mode, state string, stopped bool) {
		t.Helper()
		h := activationMux(pool, cfg, stopped)
		got := readActivation(t, h, testAdminUser())
		if got.Mode != mode || got.State != state || got.CanRequest ||
			got.IntervalHours != 24 || got.ScheduleDays != 7 || got.MaxSeconds != 300 ||
			got.MaxSteps != 12 || got.MaxTokens != 100000 || got.MaxToolCalls != 20 ||
			got.ModelPass != "auto" || got.CloneExperiments || !got.DiscoveryEnabled {
			t.Fatalf("want %s %s and default budgets, got %+v", mode, state, got)
		}
		if code, body := gatePost(t, h, firstURL, testAdminUser()); code != 409 {
			t.Fatalf("%s %s request = %d %s", mode, state, code, body)
		}
	}
	requireMode("grade_only", "disabled", false)
	cfg.Review.Enabled = false
	requireMode("off", "disabled", false)
	cfg.Review.DeepReview.Enabled = true
	requireMode("off", "disabled", false)
	cfg.Review.Enabled = true
	requireMode("report", "waiting_grade", false)
	cfg.Review.DeepReview.ProposalsEnabled = true
	requireMode("approval", "waiting_grade", false)
	seedGrade(t, rubric.NewStore(pool), nil)
	requireMode("approval", "stopped", true)
	rows, err := trigger.NewStore(pool).Pending(t.Context(), "orders")
	if err != nil || len(rows) != 0 {
		t.Fatalf("requests queued while inactive = %+v, %v", rows, err)
	}
}

func TestReviewActivationDB_RolesAndScope(t *testing.T) {
	pool := auditPool(t, "first_roles")
	seedGrade(t, rubric.NewStore(pool), nil)
	src := &dbAuthzSource{}
	src.set(testViewerUser().ID, map[string]string{"elsewhere": auth.RoleViewer})
	src.set(testOperatorUser().ID, map[string]string{"orders": auth.RoleOperator})
	h := withDatabaseAuthz(&databaseAuthz{grants: src}, activationMux(pool, firstConfig(), false))
	w := readGet(h, activationGradeURL, testViewerUser())
	if w.Code != 404 || strings.Contains(w.Body.String(), "activation") {
		t.Fatalf("out of scope grade = %d %s", w.Code, w.Body)
	}
	for _, user := range []*auth.User{nil, testViewerUser(), testOperatorUser()} {
		want := 403
		if user == nil {
			want = 401
		}
		if code, body := gatePost(t, h, firstURL, user); code != want {
			t.Fatalf("non-admin request = %d %s, want %d", code, body, want)
		}
	}
	info := readActivation(t, h, testOperatorUser())
	if info.State != "ready" || info.CanRequest || info.Coverage == nil ||
		info.Coverage.Hours != 0 || info.Coverage.RequiredHours != 269 ||
		info.Coverage.WindowHours != 336 || info.Coverage.Ready {
		t.Fatalf("operator view = %+v", info)
	}
	rows, err := trigger.NewStore(pool).Pending(t.Context(), "orders")
	if err != nil || len(rows) != 0 {
		t.Fatalf("operator queued review = %+v, %v", rows, err)
	}
}

func TestReviewActivationDB_FirstRequest(t *testing.T) {
	pool := auditPool(t, "first_http")
	seedGrade(t, rubric.NewStore(pool), nil)
	cfg := firstConfig()
	cfg.Review.MinIntervalHours = 3
	cfg.Review.DeepReview.MaxTokens = 591
	h := activationMux(pool, cfg, false)
	info := readActivation(t, h, testAdminUser())
	if !info.CanRequest || info.State != "ready" || info.MaxTokens != 591 ||
		info.ModelPass != "off" || info.IntervalHours != 3 {
		t.Fatalf("admin view = %+v", info)
	}
	for _, want := range []bool{true, false} {
		code, body := gatePost(t, h, firstURL, testAdminUser())
		var got struct {
			State   string `json:"state"`
			Created *bool  `json:"created"`
		}
		if code != 202 || json.Unmarshal(body, &got) != nil || got.State != "queued" ||
			got.Created == nil || *got.Created != want {
			t.Fatalf("request = %d %s, want created=%v", code, body, want)
		}
	}
	rows, err := trigger.NewStore(pool).Pending(t.Context(), "orders")
	if err != nil || len(rows) != 1 || rows[0].Detail["requested_by"] != float64(1) ||
		rows[0].Kind != trigger.KindEnrollment {
		t.Fatalf("queue = %+v %v", rows, err)
	}
	info = readActivation(t, h, testAdminUser())
	if info.State != "queued" || info.CanRequest || info.NotBefore == nil ||
		!info.NotBefore.Equal(rows[0].FiredAt.Add(3*time.Hour)) {
		t.Fatalf("queued activation = %+v", info)
	}
	var runs int
	err = pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.review_run
	  WHERE kind = 'review'`).Scan(&runs)
	if err != nil || runs != 0 || cfg.Review.ModelPass != "off" || cfg.Review.ProposalsAllowed() {
		t.Fatalf("request ran a review or changed policy: runs=%d, %v", runs, err)
	}
}

func TestReviewActivationDB_ObservationCannotBeSuperseded(t *testing.T) {
	pool := auditPool(t, "first_observation")
	id := seedInvestigation(t, pool)
	h := activationMux(pool, firstConfig(), false)
	info := readActivation(t, h, testAdminUser())
	if info.CanRequest || info.State != "reviewed" {
		t.Fatalf("observing view = %+v", info)
	}
	code, body := gatePost(t, h, firstURL, testAdminUser())
	if code != 409 {
		t.Fatalf("second request = %d %s", code, body)
	}
	checkInvestigation(t, pool, id, "waiting_observation", "waiting", false)
	rows, err := trigger.NewStore(pool).Pending(t.Context(), "orders")
	if len(rows) != 0 || err != nil {
		t.Fatalf("observation acquired pending trigger: %+v, %v", rows, err)
	}
}

func TestReviewActivationDB_RejectsOverridesAndFailsClosed(t *testing.T) {
	pool := auditPool(t, "first_errors")
	seedGrade(t, rubric.NewStore(pool), nil)
	h := activationMux(pool, firstConfig(), false)
	for _, payload := range []string{`{"model_pass":"on"}`, `{"database":"other"}`,
		`{"run":7}`, `{"triggers":["pre_upgrade"]}`, `null`, `{} {}`, `[]`, `bad`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", firstURL, strings.NewReader(payload))
		h.ServeHTTP(w, withUser(r, testAdminUser()))
		if w.Code != 400 {
			t.Fatalf("payload %q = %d %s", payload, w.Code, w.Body)
		}
	}
	if code, _ := gatePost(t, h, firstURL+"?database=other", testAdminUser()); code != 400 {
		t.Fatalf("ambiguous database = %d", code)
	}
	if _, err := pool.Exec(t.Context(), `ALTER TABLE sage.query_rollup_coverage
	  RENAME TO missing_coverage`); err != nil {
		t.Fatal(err)
	}
	info := readActivation(t, h, testAdminUser())
	if info.State != "unavailable" || info.CanRequest || info.Coverage != nil {
		t.Fatalf("missing coverage = %+v", info)
	}
	code, body := gatePost(t, h, firstURL, testAdminUser())
	if code != 503 || strings.Contains(string(body), "query_rollup_coverage") {
		t.Fatalf("unavailable response = %d %s", code, body)
	}
	rows, err := trigger.NewStore(pool).Pending(t.Context(), "orders")
	if err != nil || len(rows) != 0 {
		t.Fatalf("an invalid request changed state = %+v %v", rows, err)
	}
}

func TestReviewActivationDB_CostUsesLiveConfigAndDatabasePolicy(t *testing.T) {
	pool := auditPool(t, "first_cost")
	seedGrade(t, rubric.NewStore(pool), nil)
	cfg := firstConfig()
	active := config.DefaultConfig()
	active.Mode = "fleet"
	active.Review.DeepReview.Enabled = true
	active.Review.ModelRuns = 5
	active.Review.HashIdentifiers = true
	active.LLM.Enabled = true
	for _, tc := range []struct {
		mode         string
		allow, model bool
	}{{"auto", true, true}, {"on", true, true}, {"off", true, false}, {"auto", false, false}} {
		mgr := fleet.NewManager(cfg)
		active.Review.ModelPass = tc.mode
		mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
			Config: config.DatabaseConfig{Name: "orders", LLMEnabled: &tc.allow},
			Status: &fleet.InstanceStatus{Connected: true}})
		mux := http.NewServeMux()
		registerReviewRoutes(mux, mgr, config.NewConfigController(active, nil))
		got := readActivation(t, mux, testAdminUser())
		if got.ModelPass != tc.mode || got.ModelPossible != tc.model || !got.FleetTriagePossible ||
			got.ModelRuns != 5 || !got.HashIdentifiers || !got.CanRequest {
			t.Fatalf("active cost view %+v = %+v", tc, got)
		}
	}
}

func TestReviewActivationDB_CalendarAndPriorityEvent(t *testing.T) {
	pool := auditPool(t, "first_calendar")
	cfg := firstConfig()
	cfg.Review.DeepReview.ScheduleDays = 5
	h := activationMux(pool, cfg, false)
	s := rubric.NewStore(pool)
	ctx := t.Context()
	id, err := s.Start(ctx, rubric.RunSpec{Database: "orders", Kind: rubric.KindReview,
		RubricVersion: rubric.Version})
	if err != nil {
		t.Fatal(err)
	}
	g := rubric.Compute(rubric.V1(), nil)
	if err = s.Finish(ctx, id, rubric.RunDone, &g, ""); err != nil {
		t.Fatal(err)
	}
	queue := trigger.NewStore(pool)
	last, ok, err := queue.LastFullReview(ctx, "orders")
	if !ok || err != nil || last.ID != id {
		t.Fatalf("last review=%+v, %v", last, err)
	}
	view := readActivation(t, h, testAdminUser())
	if !view.CanRequest || view.State != "ready" || view.CalendarAt == nil ||
		!view.CalendarAt.Equal(last.FinishedAt.AddDate(0, 0, 5)) || view.Coverage != nil {
		t.Fatalf("calendar view=%+v", view)
	}
	hub := trigger.NewHub()
	hub.Register("orders", queue, 1<<30)
	if err := hub.PreUpgrade(ctx, "orders", 17, "pg_upgrade", time.Now()); err != nil {
		t.Fatal(err)
	}
	view = readActivation(t, h, testAdminUser())
	if view.CanRequest || view.State != "queued" || view.NotBefore != nil || view.CalendarAt != nil {
		t.Fatalf("priority trigger advertised as delayed=%+v", view)
	}
	code, body := gatePost(t, h, firstURL, testAdminUser())
	if code != 202 || !strings.Contains(string(body), `"created":false`) {
		t.Fatalf("priority event request=%d %s", code, body)
	}
}

func TestReviewActivationDB_UnknownAndDisconnected(t *testing.T) {
	h := activationMux(nil, firstConfig(), false)
	for url, want := range map[string]int{
		firstURL: 503, "/api/v1/databases/missing/review/first": 404,
	} {
		code, body := gatePost(t, h, url, testAdminUser())
		if code != want || strings.Contains(string(body), "queued") {
			t.Fatalf("no route to member %s = %d %s", url, code, body)
		}
	}
}

// A known record, run or error must not need another queue or coverage
// read every time the Review page polls. Deliberately do not provide a pool.
func TestReviewActivationPollingReusesGradeRead(t *testing.T) {
	access := reviewAccess{mgr: fleet.NewManager(firstConfig())}
	inst := &fleet.DatabaseInstance{Name: "orders"}
	known := &reviewRecord{}
	running := &reviewRunning{Kind: rubric.KindReview, ID: 89}
	for _, tc := range []struct {
		report reviewGradeResponse
		state  string
	}{
		{reviewGradeResponse{Investigation: known}, "reviewed"},
		{reviewGradeResponse{InvestigationError: "failed"}, "unavailable"},
		{reviewGradeResponse{Running: running}, "running"},
		{reviewGradeResponse{Running: running, Investigation: known}, "reviewed"},
	} {
		v := access.activation(t.Context(), inst, testAdminUser(), &tc.report)
		if v.State != tc.state || v.CanRequest || v.Coverage != nil {
			t.Fatalf("polling state = %+v, want %s", v, tc.state)
		}
	}
}

func TestReviewActivationDB_PersistedStopPrecedesCachedStatus(t *testing.T) {
	pool := auditPool(t, "first_durable_stop")
	seedGrade(t, rubric.NewStore(pool), nil)
	h := activationMux(pool, firstConfig(), false)
	if err := executor.SetEmergencyStop(t.Context(), pool, true, "test"); err != nil {
		t.Fatal(err)
	}
	view := readActivation(t, h, testAdminUser())
	if view.State != "stopped" || view.CanRequest {
		t.Fatalf("durable stop not visible: %+v", view)
	}
	if code, body := gatePost(t, h, firstURL, testAdminUser()); code != 409 {
		t.Fatalf("request while stopped: %d %s", code, body)
	}
	if err := executor.SetEmergencyStop(t.Context(), pool, false, "test"); err != nil {
		t.Fatal(err)
	}
	view = readActivation(t, h, testAdminUser())
	if view.State != "ready" || !view.CanRequest {
		t.Fatalf("durable resume not visible: %+v", view)
	}
}
