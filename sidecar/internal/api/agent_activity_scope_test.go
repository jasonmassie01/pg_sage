package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard/broker"
)

const activityScopePath = "/api/v1/agents/" + activityTestPrincipal + "/activity"

// The parser must not silently broaden one activity request into a wider scan.
func TestAgentActivityGuardScope(t *testing.T) {
	reader := &fakeActivity{}
	mux := activityMux(reader)
	for _, raw := range []string{
		"cursor=8", "databse=orders", "database=", "database=orders&database=other",
		"database=abc%xx", "database=orders;cursor=3", "database=%20", "limit=",
		"from=&to=2026-09-02T00:00:00Z", "limit=2&limit=3", "database=orders&cursor=",
		"database=orders&cursor=4&cursor=3", "partial=ok", "partial=1&partial=1",
		"database=orders&cursor=9&partial=1",
	} {
		code, body := doJSON(t, mux, operatorUser(), "GET", activityScopePath+"?"+raw, nil)
		if code != 422 || body["code"] != "invalid_arguments" || reader.calls != 0 {
			t.Errorf("%s yielded %d %v, reader calls=%d", raw, code, body, reader.calls)
		}
	}
}

func TestAgentActivityStableInterval(t *testing.T) {
	reader := &fakeActivity{out: []broker.Activity{{Database: "app"}}}
	mux := activityMux(reader)
	raw := "database=app&from=2026-09-01T12:00:00.000017%2B02:00&to=2026-09-01T11:00:00Z"
	code, body := doJSON(t, mux, operatorUser(), "GET", activityScopePath+"?"+raw, nil)
	if code != 200 || body["from"] != "2026-09-01T10:00:00.000017Z" ||
		body["to"] != "2026-09-01T11:00:00Z" || body["principal_id"] != activityTestPrincipal {
		t.Fatalf("lost the exact requested audit interval: %d %v", code, body)
	}
	code, body = doJSON(t, mux, operatorUser(), "GET", activityScopePath, nil)
	from, _ := body["from"].(string)
	to, _ := body["to"].(string)
	if code != 200 || from != reader.req.From.UTC().Format(time.RFC3339Nano) ||
		to != reader.req.To.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("advertised a different interval: %d %v vs %+v", code, body, reader.req)
	}
}

func TestAgentActivityPrivateResponse(t *testing.T) {
	for _, path := range []string{activityScopePath, activityScopePath + "?limit=0"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		activityMux(&fakeActivity{}).ServeHTTP(w, withUser(req, operatorUser()))
		if got := w.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("agent activity %s cache = %q", path, got)
		}
	}
}

func TestAgentActivityWrongDatabase(t *testing.T) {
	reader := &fakeActivity{out: []broker.Activity{{Database: "foreign"}}}
	code, body := doJSON(t, activityMux(reader), operatorUser(), "GET",
		activityScopePath+"?database=expected", nil)
	if code != 503 || body["items"] != nil || body["code"] != "unavailable" {
		t.Fatalf("mismatched database must fail closed: %d %v", code, body)
	}
}

// PostgreSQL and pgx represent these audit bounds in microseconds. Reporting
// finer precision can put a row actually returned by the server out of range.
func TestAgentActivityPostgresPrecision(t *testing.T) {
	reader := &fakeActivity{}
	mux := activityMux(reader)
	raw := "?from=2026-12-01T15:00:00.000019999Z&to=2026-12-02T15:00:00.000029999Z"
	code, body := doJSON(t, mux, operatorUser(), "GET", activityScopePath+raw, nil)
	if code != 200 || body["from"] != "2026-12-01T15:00:00.000019Z" ||
		body["to"] != "2026-12-02T15:00:00.000029Z" || reader.req.From.Nanosecond() != 19000 {
		t.Errorf("wrong PostgreSQL bounds %+v %v", reader.req, body)
	}
	raw = "?from=2026-12-01T15:00:00.000019001Z&to=2026-12-01T15:00:00.000019999Z"
	code, body = doJSON(t, mux, operatorUser(), "GET", activityScopePath+raw, nil)
	if code != 422 || body["code"] != "invalid_arguments" || reader.calls != 1 {
		t.Fatalf("empty PostgreSQL interval reached the reader: %d %v", code, body)
	}
}
