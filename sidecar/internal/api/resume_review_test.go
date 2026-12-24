package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/fleet"
)

// Use the public inventory, including its decimal and date serialization,
// rather than building a review from internal manager state.
type resumeMember struct {
	Name      string `json:"name"`
	ID        int    `json:"database_id"`
	StoppedAt string `json:"emergency_stopped_at"`
	Key       string `json:"registration_key"`
	StopKey   string `json:"stop_key"`
	IsStopped bool   `json:"emergency_stopped"`
}

type resumeInventory struct {
	Databases []resumeMember `json:"databases"`
	Summary   struct {
		At string `json:"fleet_stopped_at"`
	} `json:"summary"`
}

func readResumeInventory(t *testing.T, r http.Handler) resumeInventory {
	t.Helper()
	w := get(t, r, "/api/v1/databases")
	var got resumeInventory
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 ||
		len(got.Databases) == 0 {
		t.Fatalf("inventory: HTTP %d, %v", w.Code, err)
	}
	return got
}

func reviewedBody(t *testing.T, r http.Handler, scope string) string {
	t.Helper()
	view := readResumeInventory(t, r)
	var targets []map[string]any
	for _, db := range view.Databases {
		if scope != "all" && db.Name != scope {
			continue
		}
		row := map[string]any{"name": db.Name, "database_id": db.ID, "registration_key": db.Key}
		if db.IsStopped {
			row["stopped_at"] = db.StoppedAt
			row["stop_key"] = db.StopKey
		}
		targets = append(targets, row)
	}
	body := map[string]any{
		"user_id": 2, "role": "operator", "scope": scope, "targets": targets,
	}
	if view.Summary.At != "" {
		body["fleet_stopped_at"] = view.Summary.At
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const resumeOrders = "/api/v1/resume?database=orders"

func sendReviewed(r http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Pg-Sage-Resume", "reviewed-v1")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func latchForReview(t *testing.T, mgr *fleet.DatabaseManager, scope string) {
	t.Helper()
	if _, err := mgr.EmergencyStopStrict(scope, "on-call"); err != nil {
		t.Fatal(err)
	}
}

func TestReviewedResumeStandaloneAndLegacy(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	for _, body := range []string{"", "{}", "{ \n }"} {
		latchForReview(t, mgr, "orders")
		w := post(t, r, resumeOrders, body)
		if w.Code != 200 || mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("legacy %q: %d %s", body, w.Code, w.Body.String())
		}
	}
	latchForReview(t, mgr, "orders")
	row := readResumeInventory(t, r).Databases[0]
	if !row.IsStopped || row.ID != 0 || row.Key == "" || row.StopKey == "" || row.StoppedAt == "" {
		t.Fatalf("missing standalone runtime or stop identity: %+v", row)
	}
	body := reviewedBody(t, r, "orders")
	w := sendReviewed(r, resumeOrders, body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"resumed":1`) {
		t.Fatalf("reviewed: %d %s", w.Code, w.Body.String())
	}
	key := row.Key
	row = readResumeInventory(t, r).Databases[0]
	if row.IsStopped || row.Key != key || row.StopKey != "" || row.StoppedAt != "" {
		t.Fatalf("release leaked a stop generation: %+v", row)
	}
	if w := sendReviewed(r, resumeOrders, body); w.Code != 409 {
		t.Fatalf("replayed review returned %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeBodyMustNotFallThrough(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	valid := reviewedBody(t, r, "orders")
	bad := []string{
		"", "{}", "{ }", "null", "[]", "false", "{", valid + "{}", valid + "x",
		`{"unexpected":true}`, strings.Repeat(" ", 1<<20) + valid,
		strings.Replace(valid, `"database_id":0,`, "", 1),
		strings.Replace(valid, `"database_id":0`, `"database_id":null`, 1),
		strings.Replace(valid, `"database_id":0`, `"database_id":-1`, 1),
		strings.Replace(valid, `"user_id":2`, `"user_id":"2"`, 1),
		strings.Replace(valid, `"user_id":2`, `"user_id":0`, 1),
		strings.Replace(valid, `"operator"`, `"viewer"`, 1),
		strings.Replace(valid, `"registration_key":`, `"clock":`, 1),
		strings.Replace(valid, `"stopped_at":`, `"stopped_at":null,"extra":`, 1),
		strings.Replace(valid, `"stopped_at":`, `"stopped_at":123,"when":`, 1),
	}
	for i, body := range bad {
		w := sendReviewed(r, resumeOrders, body)
		if w.Code != 400 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("malformed review %d returned %d %s", i, w.Code, w.Body.String())
		}
	}
}

func TestReviewedResumeGuardsIdentityBeforeMutation(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	current := reviewedBody(t, r, "orders")
	changes := []struct{ from, to string }{
		{`"user_id":2`, `"user_id":7`},
		{`"operator"`, `"admin"`},
		{`"database_id":0`, `"database_id":27`},
		{`"name":"orders"`, `"name":"billing"`},
		{`"scope":"orders"`, `"scope":"all"`},
	}
	for _, c := range changes {
		changed := strings.Replace(current, c.from, c.to, 1)
		// Even if a proxy strips the header, a supplied guard must be checked.
		w := post(t, r, resumeOrders, changed)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "refresh") ||
			!mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("identity %q: %d %s", c.from, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/api/v1/resume", resumeOrders + "&database=orders"} {
		w := sendReviewed(r, path, current)
		if (w.Code != 409 && w.Code != 400) || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("scope %q: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestReviewedResumeFleetMatchesExactRoster(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "")
	one := reviewedBody(t, r, "all")
	addLateDatabase(mgr)
	if w := sendReviewed(r, "/api/v1/resume", one); w.Code != 409 || !mgr.FleetStopped() {
		t.Fatalf("expanded fleet: %d %s", w.Code, w.Body.String())
	}
	if w := sendReviewed(r, resumeOrders, reviewedBody(t, r, "orders")); w.Code != 409 ||
		!strings.Contains(w.Body.String(), "resume all first") {
		t.Fatalf("individual resume: %d %s", w.Code, w.Body.String())
	}
	current := reviewedBody(t, r, "all")
	w := sendReviewed(r, "/api/v1/resume", current)
	if w.Code != 200 || mgr.FleetStopped() || !strings.Contains(w.Body.String(), `"resumed":2`) {
		t.Fatalf("fleet review: %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeReplacementInheritsStopNotReview(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	old := reviewedBody(t, r, "orders")
	inst := &fleet.DatabaseInstance{
		Name: "orders", Status: &fleet.InstanceStatus{Connected: true},
		RegisteredAt: mgr.GetInstance("orders").RegisteredAt,
	}
	mgr.RegisterInstance(inst)
	if w := sendReviewed(r, resumeOrders, old); w.Code != 409 || !mgr.InstanceStopped(inst) {
		t.Fatalf("reused name: %d %s", w.Code, w.Body.String())
	}
	if w := sendReviewed(r, resumeOrders, reviewedBody(t, r, "orders")); w.Code != 200 ||
		mgr.InstanceStopped(inst) {
		t.Fatalf("new review: %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumePersistedPostgres(t *testing.T) {
	pool := stopTestDB(t)
	r, mgr := stopRouter(t, pool, testOperatorUser())
	latchForReview(t, mgr, "orders")
	old := reviewedBody(t, r, "orders")
	if w := post(t, r, "/api/v1/emergency-stop?database=orders", ""); w.Code != 200 {
		t.Fatalf("second stop: %d %s", w.Code, w.Body.String())
	}
	if w := sendReviewed(r, resumeOrders, old); w.Code != 409 {
		t.Fatalf("stale review: %d %s", w.Code, w.Body.String())
	}
	if state, by := persistedStopActor(t, pool); state != "true" || by != "operator@test.com" {
		t.Fatalf("stale request edited durable state: %q %q", state, by)
	}
	if w := sendReviewed(r, resumeOrders, reviewedBody(t, r, "orders")); w.Code != 200 {
		t.Fatalf("fresh review: %d %s", w.Code, w.Body.String())
	}
	if state, by := persistedStopActor(t, pool); state != "false" || by != "operator@test.com" {
		t.Fatalf("fresh request did not persist: %q %q", state, by)
	}
}

func TestReviewedResumeVersionAndActor(t *testing.T) {
	user := testOperatorUser()
	r, mgr := stopRouter(t, nil, user)
	latchForReview(t, mgr, "orders")
	current := reviewedBody(t, r, "orders")
	for _, version := range []string{"", "reviewed-v2", "reviewed-v1, reviewed-v1"} {
		req := httptest.NewRequest("POST", resumeOrders, strings.NewReader(current))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Pg-Sage-Resume", version)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != 400 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("bad version %q: %d %s", version, rec.Code, rec.Body.String())
		}
	}
	user.ID++
	if w := sendReviewed(r, resumeOrders, current); w.Code != 409 {
		t.Fatalf("different operator: %d %s", w.Code, w.Body.String())
	}
	user.ID--
	user.Role = "viewer"
	if w := sendReviewed(r, resumeOrders, current); w.Code != 403 {
		t.Fatalf("lost role: %d %s", w.Code, w.Body.String())
	}
	if !mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatal("a stale actor cleared the stop")
	}
}

func TestReviewedResumeRejectsAmbiguousOrEmptyQuery(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "")
	valid := reviewedBody(t, r, "all")
	for _, q := range []string{
		"database=", "database", "database=invalid%zz", "database=orders;x=y",
		"database=orders&database=orders", "database=&database=orders",
		"databse=orders", "Database=orders", "tag=payments", "scope=orders",
		"database=orders&scope=all",
	} {
		for _, body := range []string{valid, "{}"} {
			w := post(t, r, "/api/v1/resume?"+q, body)
			if w.Code != 400 || !mgr.FleetStopped() ||
				!mgr.InstanceStopped(mgr.GetInstance("orders")) {
				t.Fatalf("ambiguous scope %q: HTTP %d %s", q, w.Code, w.Body.String())
			}
		}
	}
}

func TestReviewedResumeRejectsAmbiguousJSON(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	valid := reviewedBody(t, r, "orders")
	for i, body := range []string{
		`{"scope":"other",` + valid[1:],
		`{"Role":"admin",` + valid[1:],
		`{"\u0075ser_id":3,` + valid[1:],
		strings.Replace(valid, `"name":`, `"name":"other","name":`, 1),
		strings.Replace(valid, `"name":`, `"NAME":"other","name":`, 1),
		"\v" + valid, "{\v}",
	} {
		w := post(t, r, resumeOrders, body)
		if w.Code != 400 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("ambiguous JSON #%d: HTTP %d %s", i, w.Code, w.Body.String())
		}
	}
}

func TestReviewedResumeUnsupportedVersionsNeverFallBack(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	for _, versions := range [][]string{{""}, {"other"}, {"reviewed-v1", "reviewed-v1"}} {
		req := httptest.NewRequest("POST", resumeOrders, nil)
		req.Header.Set("Content-Type", "application/json")
		for _, v := range versions {
			req.Header.Add("X-Pg-Sage-Resume", v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 400 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("unsupported version %q: HTTP %d %s", versions, w.Code, w.Body.String())
		}
	}
}

func TestReviewedResumeViewerDeniedAndAdminAccepted(t *testing.T) {
	viewer, mgr := stopRouter(t, nil, testViewerUser())
	latchForReview(t, mgr, "orders")
	w := sendReviewed(viewer, resumeOrders, reviewedBody(t, viewer, "orders"))
	if w.Code != 403 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatalf("viewer released a stop: HTTP %d %s", w.Code, w.Body.String())
	}
	admin, mgr := stopRouter(t, nil, testAdminUser())
	latchForReview(t, mgr, "orders")
	body := strings.NewReplacer(`"user_id":2`, `"user_id":1`, `"operator"`, `"admin"`).
		Replace(reviewedBody(t, admin, "orders"))
	w = sendReviewed(admin, resumeOrders, body)
	if w.Code != 200 || mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatalf("admin release: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeSingleRequiresStoppedAt(t *testing.T) {
	r, mgr := stopRouter(t, nil, testOperatorUser())
	latchForReview(t, mgr, "orders")
	current := reviewedBody(t, r, "orders")
	stamp := readResumeInventory(t, r).Databases[0].StoppedAt
	// A null timestamp is equivalent to omitting stopped_at for the Go decoder.
	bad := strings.Replace(current, `"`+stamp+`"`, "null", 1)
	w := sendReviewed(r, resumeOrders, bad)
	if w.Code != 400 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatalf("release with no stop time: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeAuthenticationAppliesToLegacyAndGuardedClients(t *testing.T) {
	r, mgr := stopRouter(t, nil, nil)
	latchForReview(t, mgr, "orders")
	for _, w := range []*httptest.ResponseRecorder{
		post(t, r, resumeOrders, "{}"), sendReviewed(r, resumeOrders, "{}"),
	} {
		if w.Code != http.StatusUnauthorized || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("unauthenticated release: HTTP %d %s", w.Code, w.Body.String())
		}
	}
}
