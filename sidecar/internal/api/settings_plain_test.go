package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestPlainSettingAllowList(t *testing.T) {
	c := config.DefaultConfig()
	c.LLM.APIKey = "private-key"
	c.LLM.Endpoint = "https://key@host"
	c.LLM.DailyTokens = 65000
	c.LLM.UseDailyTokens = true
	fields := plainValues(c)
	if fields["ai_limit"] != float64(65000) || plainKeys["ai_limit"] != "llm.daily_tokens" {
		t.Fatalf("wrong daily token owner: %#v", fields)
	}
	b, err := json.Marshal(fields)
	if err != nil || bytes.Contains(b, []byte("private-key")) || bytes.Contains(b, []byte("@host")) {
		t.Fatalf("private data leaked or marshal failed")
	}
	for _, tc := range []struct {
		key  string
		in   any
		want string
	}{
		{"weekly_note", "Monday", "0 9 * * 1"}, {"weekly_note", "Friday", "0 9 * * 5"},
		{"weekly_note", "Off", "off"}, {"public_url", "https://sage.example/p/", "https://sage.example/p"},
		{"change_window", "weeknights", "weeknights"}, {"ai_limit", float64(50000), "50000"},
		{"ai_limit", float64(50000000), "50000000"}, {"ai_limit", float64(0), "0"},
	} {
		out, err := plainChange(tc.key, tc.in)
		if err != nil || out != tc.want {
			t.Errorf("%s: %q %v", tc.key, out, err)
		}
	}
	for _, tc := range []struct {
		k string
		v any
	}{
		{"weekly_note", nil}, {"weekly_note", "Tuesday"}, {"change_window", "once"},
		{"llm.api_key", "new"}, {"public_url", "http://name:secret@x"},
		{"ai_limit", float64(49999)}, {"ai_limit", float64(50000001)},
		{"ai_limit", "1"}, {"ai_limit", float64(-1)}, {"ai_limit", float64(0.5)},
	} {
		if v, err := plainChange(tc.k, tc.v); err == nil || v != "" {
			t.Errorf("accepted %s: %q", tc.k, v)
		}
	}
}

func TestPlainSettingsReadOnlyAndScope(t *testing.T) {
	c := config.DefaultConfig()
	c.LLM.APIKey = "private-key"
	get := plainSettingsHandler(nil, nil, config.NewConfigController(c, nil), nil)
	w := httptest.NewRecorder()
	get(w, httptest.NewRequest(http.MethodGet, "/?database=all", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-key") ||
		!strings.Contains(w.Body.String(), "\"editable\":false") || !strings.Contains(w.Body.String(), "weekly_note") {
		t.Fatalf("unexpected read-only view %d", w.Code)
	}
	w = httptest.NewRecorder()
	get(w, httptest.NewRequest(http.MethodGet, "/?database=all&database=prod", nil))
	if w.Code != 400 || strings.Contains(w.Body.String(), "weekly_note") {
		t.Fatalf("ambiguous database was readable")
	}
}

func TestPlainConfigEditBindsPreviousValue(t *testing.T) {
	cs, user := contractSetup(t)
	c := config.DefaultConfig()
	c.API.PublicURL = "https://old.test"
	ctrl := config.NewConfigController(c, nil)
	h := plainSettingsUpdateHandler(cs, nil, ctrl, nil)
	mux := http.NewServeMux()
	mux.Handle("PUT /settings/{key}", h)
	path := "/settings/public_url?database=all"
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"was":"wrong","value":"https://new.test"}`, 409},
		{`{"was":"https://old.test","value":"https://name:secret@x"}`, 400},
		{`{"was":"https://old.test","value":"https://new.test/"}`, 200},
		{`{"was":"https://old.test","value":"https://another.test"}`, 409},
	} {
		w := doRequestWithUser(mux.ServeHTTP, "PUT", path, tc.body, user)
		if w.Code != tc.status {
			t.Fatalf("code %d want %d: %s", w.Code, tc.status, w.Body.String())
		}
	}
	if got := ctrl.Desired().Config.API.PublicURL; got != "https://new.test" {
		t.Fatalf("saved %q", got)
	}
}
