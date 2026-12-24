package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetupStatusComesFromEvidence(t *testing.T) {
	v := setupProgress("", nil, nil)
	b, err := json.Marshal(v)
	if err != nil || v.Done != 0 || v.Of != 5 || v.Next == nil || v.Next.Step != 1 ||
		!strings.Contains(string(b), `"database":null`) {
		t.Fatalf("%s %v", b, err)
	}
	v = setupProgress("shop", map[string]bool{"connect": true, "reach": true},
		[]string{"access", "reach", "other"})
	if v.Done != 2 || v.Next == nil || v.Next.Step != 3 || v.Steps[4].State != "done" ||
		v.Steps[1].State != "skipped" || v.Steps[2].ID != "backup" {
		t.Fatalf("%+v", v)
	}
	v = setupProgress("shop", map[string]bool{"connect": true},
		[]string{"access", "backup", "permission", "reach"})
	if v.Next != nil || v.Done != 1 {
		t.Fatalf("skips counted as complete: %+v", v)
	}
}

func TestSetupSkipIsBoundToOneRegistration(t *testing.T) {
	for _, v := range []string{
		`{"database":"shop","step":"connect","registration_key":"k"}`,
		`{"database":"all","step":"reach","registration_key":"k"}`,
		`{"database":"shop","step":"access","step":"reach","registration_key":"k"}`,
		`{"database":"shop","step":"model","registration_key":"k"}`,
		`{"database":"shop","step":"access"}`,
		`{"database":"shop","step":"access","registration_key":"k","done":true}`,
	} {
		if _, err := readSkip([]byte(v)); err == nil {
			t.Fatal("accepted", v)
		}
	}
	p, err := readSkip([]byte(`{"database":"shop","step":"backup","registration_key":"k"}`))
	if err != nil || p.Step != "backup" || p.Database != "shop" || p.Key != "k" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestSetupHeadReadsOnlyTheTargetFromTheQuery(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		r := httptest.NewRequest(method, "/api/v1/setup?database=orders", strings.NewReader(
			`{"database":"other","step":"access","registration_key":"other"}`))
		w := httptest.NewRecorder()
		got, ok := skipRequest(w, r)
		if !ok || got.Database != "orders" || got.Step != "" || got.Key != "" {
			t.Fatalf("%s read attempted a skip or required admin: %+v HTTP %d", method, got, w.Code)
		}
	}
}
