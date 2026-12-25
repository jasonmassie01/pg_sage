package llm

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestConnectAnswersRequireARealToolCall(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		tools  bool
		code   string
	}{
		{200, `{"role":"assistant","content":"OK"}`, false, ""},
		{200, `{"role":"assistant","tool_calls":[{"id":"x","type":"function",
    "function":{"name":"confirm","arguments":"{}"}}]}`, true, ""},
		{401, "", false, "key_refused"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("keyless request had authorization")
			}
			w.WriteHeader(tc.status)
			if tc.status != 200 {
				fmt.Fprint(w, "private error from provider")
				return
			}
			fmt.Fprintf(w, `{"choices":[{"message":%s,"finish_reason":"stop"}],
    "usage":{"total_tokens":14}}`, tc.body)
		}))
		c := config.LLMConfig{Enabled: true, Endpoint: srv.URL + "/v1", Model: "local-example", TimeoutSeconds: 2}
		got := Check(t.Context(), c, srv.Client())
		srv.Close()
		if got.CanTools != tc.tools || got.Code != tc.code || strings.Contains(got.Code, "private") ||
			got.Code == "" && got.Tokens != 14 {
			t.Errorf("status %d result %+v", tc.status, got)
		}
	}
}
