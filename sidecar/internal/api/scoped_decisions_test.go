package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard/grants"
	"github.com/pg-sage/sidecar/internal/store"
)

func TestAgentGrantRoutesRequireReviewedRequest(t *testing.T) {
	for _, action := range []string{"approve", "deny"} {
		f := &fakeGrants{}
		path := "/api/v1/agents/" + testAgent + "/grant-requests/5/" + action
		code, body := doJSON(t, grantMux(f), operatorUser(), "POST", path,
			map[string]any{"database": "billing"})
		if code != 422 || body["code"] != "invalid_arguments" || f.id != 0 {
			t.Errorf("unreviewed %s returned %d %v and forwarded id %d", action, code, body, f.id)
		}
	}
}

func TestManagedUpdateBindsReviewedTarget(t *testing.T) {
	pool, _ := phase2RequireDB(t)
	deps := &DatabaseDeps{Store: store.NewDatabaseStore(pool, p2Key)}
	base := `"name":"beta","host":"db.example.com","port":5432,"database_name":"app",` +
		`"username":"observer"`
	options := `,"sslmode":"require","trust_level":"observation","execution_mode":"approval"`
	w := callDB(t, createManagedDBHandler(deps), "POST", "",
		`{`+base+options+`,"password":"test-only"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	id := int(decodeRecord(t, w)["id"].(float64))
	t.Cleanup(func() {
		if err := deps.Store.Delete(context.WithoutCancel(t.Context()), id); err != nil {
			t.Errorf("clean up DB %d: %v", id, err)
		}
	})
	update := strings.Replace(base, "app", "replacement", 1) + options
	for _, wrong := range []string{"beta", "db.example.com", "5432", "app", "observer"} {
		was := strings.Replace(base, wrong, "0"+wrong, 1)
		if wrong == "5432" {
			was = strings.Replace(base, wrong, "5433", 1)
		}
		w = callDB(t, updateManagedDBHandler(deps), "PUT", strconv.Itoa(id),
			`{`+update+`,"was":{`+was+`}}`)
		if w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"target_changed"`) {
			t.Fatalf("wrong %q = %d %s, want conflict", wrong, w.Code, w.Body.String())
		}
	}
	got, err := deps.Store.Get(t.Context(), id)
	if err != nil || got.DatabaseName != "app" {
		t.Fatalf("rejected edit changed registration %d (read error %v)", id, err)
	}
	w = callDB(t, updateManagedDBHandler(deps), "PUT", strconv.Itoa(id),
		`{`+update+`,"was":{`+base+`}}`)
	if w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "Enter the password for the new database connection.") {
		t.Fatalf("accepted database move without fresh credential: HTTP %d", w.Code)
	}
	w = callDB(t, updateManagedDBHandler(deps), "PUT", strconv.Itoa(id),
		`{`+update+`,"password":"replacement-fixture","was":{`+base+`}}`)
	if w.Code != 200 || decodeRecord(t, w)["database_name"] != "replacement" {
		t.Fatalf("matching target = %d %s", w.Code, w.Body.String())
	}
}

func TestAgentGrantRoutesRejectChangedRequests(t *testing.T) {
	for _, action := range []string{"approve", "deny"} {
		f := &fakeGrants{err: grants.ErrRequestChanged}
		path := "/api/v1/agents/" + testAgent + "/grant-requests/5/" + action
		hash := strings.Repeat("b", 64)
		in := map[string]any{"database": "billing", "request_hash": hash}
		code, body := doJSON(t, grantMux(f), operatorUser(), "POST", path, in)
		if code != 409 || body["code"] != "request_changed" || f.hash != hash ||
			body["fix"] != "Look at it again, then choose." || body["ref"] == "" {
			t.Errorf("stale %s returned %d %v with hash %q", action, code, body, f.hash)
		}
	}
}
