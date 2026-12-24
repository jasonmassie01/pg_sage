package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard/broker"
)

type fleetActivityFake struct {
	fakeActivity
	page ActivityReport
	err  error
	hits int
}

func (r *fleetActivityFake) AgentActivityReport(_ context.Context,
	req broker.ActivityRequest) (ActivityReport, error) {
	r.hits++
	r.req = req
	return r.page, r.err
}

func TestAgentActivityCoverage(t *testing.T) {
	report := ActivityReport{Items: []broker.Activity{{Database: "orders"}},
		Gaps: []ActivityGap{{Database: "billing", Reason: "unbound"},
			{Database: "catalog", Reason: "unavailable"}}}
	reader := &fleetActivityFake{page: report}
	mux := activityMux(reader)
	path := activityScopePath + "?partial=1&limit=21"
	if code, _ := doJSON(t, mux, viewerUser(), "GET", path, nil); code != 403 || reader.hits != 0 {
		t.Fatalf("viewer got %d or queried the fleet", code)
	}
	code, body := doJSON(t, mux, operatorUser(), "GET", path, nil)
	if code != 200 || reader.hits != 1 || reader.calls != 0 ||
		reader.req.PrincipalID != activityTestPrincipal || reader.req.Limit != 21 {
		t.Fatalf("operator request did not target one agent: %d %+v", code, reader)
	}
	items, _ := body["items"].([]any)
	gaps, _ := body["gaps"].([]any)
	if len(items) != 1 || len(gaps) != 2 ||
		items[0].(map[string]any)["database"] != "orders" ||
		gaps[0].(map[string]any)["database"] != "billing" ||
		gaps[0].(map[string]any)["reason"] != "unbound" ||
		gaps[1].(map[string]any)["reason"] != "unavailable" {
		t.Fatalf("incomplete coverage report: %v", body)
	}
	code, _ = doJSON(t, mux, operatorUser(), "GET", activityScopePath, nil)
	if code != 200 || reader.hits != 1 || reader.calls != 1 {
		t.Fatal("legacy request opted into a partial report")
	}
}

func TestAgentActivityEmptyOrInconsistentCoverage(t *testing.T) {
	reader := &fleetActivityFake{}
	mux := activityMux(reader)
	path := activityScopePath + "?partial=1"
	code, body := doJSON(t, mux, operatorUser(), "GET", path, nil)
	if code != 200 || body["items"] == nil || body["gaps"] == nil {
		t.Fatalf("nil must be explicit empty arrays: %d %v", code, body)
	}
	for _, invalid := range []ActivityReport{
		{Items: []broker.Activity{{Database: ""}}},
		{Items: []broker.Activity{{Database: "a"}, {Database: "a"}}},
		{Items: []broker.Activity{{Database: "a"}},
			Gaps: []ActivityGap{{Database: "a", Reason: "unbound"}}},
		{Gaps: []ActivityGap{{Database: "a", Reason: "private backend error"}}},
	} {
		reader.page = invalid
		code, body = doJSON(t, mux, operatorUser(), "GET", path, nil)
		if code != http.StatusServiceUnavailable || body["code"] != "unavailable" ||
			body["items"] != nil || body["gaps"] != nil {
			t.Fatalf("malformed response escaped: %d %v", code, body)
		}
	}
	reader.err = broker.ErrInvalid
	code, body = doJSON(t, mux, operatorUser(), "GET", path, nil)
	if code != 422 || body["items"] != nil || body["code"] != "invalid_arguments" {
		t.Fatalf("reader failure: %d %v", code, body)
	}
	code, body = doJSON(t, activityMux(&fakeActivity{}), operatorUser(), "GET", path, nil)
	if code != 503 || body["items"] != nil || body["code"] != "unavailable" {
		t.Fatalf("a reader with unknown coverage reported success: %d %v", code, body)
	}
}
