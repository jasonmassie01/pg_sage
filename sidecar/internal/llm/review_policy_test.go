package llm

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// The client serializes real tool requests into a private transport. No keys or
// network are used. Independent clients exercise both first and corrective turns.
func TestCarbonReviewEndpointForms(t *testing.T) {
	const endpoint = carbonReviewURL
	for _, tc := range []struct {
		name, url, effort, want string
	}{
		{"slash", endpoint + "/", "auto", "low"},
		{"chat", endpoint + "/chat", "", "low"},
		{"full", endpoint + "/chat/completions", "auto", "low"},
		{"full slash", endpoint + "/chat/completions/", "auto", "low"},
		{"explicit", endpoint + "/chat/completions", "high", "high"},
		{"query", endpoint + "/chat/completions?mode=1", "auto", ""},
		{"fragment", endpoint + "/chat#suffix", "auto", ""},
		{"extra path", endpoint + "/other/chat/completions", "auto", ""},
		{"different host", "https://google.invalid/v1beta/openai/chat", "auto", ""},
		{"wrong scheme", "http://generativelanguage.googleapis.com/v1beta/openai", "auto", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, reqs := carbonWireClient(t, "gemini-4-carbon", tc.url, tc.effort)
			ctx := WithPurpose(t.Context(), PurposeReview)
			opts := []ToolOptions{firstReviewOptions(t), correctiveToolOptions(t)}
			for _, opt := range opts {
				checkCarbonTurn(t, ctx, c, reqs, evidenceTools, opt, tc.want)
			}
		})
	}
}

// Exercise classification before retry logic without holding real signed turns.
func TestSignedToolFailureWithholdsBodyAndPreservesClass(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  string
		body   string
	}{
		{503, "server", "sensitive upstream trace"},
		{400, "caller", "sensitive malformed input"},
		{401, "auth", "sensitive credentials"},
		{408, "timeout", ""},
		{429, "rate", "sensitive quota data"},
	} {
		c := &Client{}
		failure := providerReply{signed: true, status: tc.status, body: []byte(tc.body)}
		err := c.statusError(config.LLMConfig{}, wireShape{}, true, failure)
		if err == nil || ErrorClass(err) != tc.class ||
			!strings.Contains(err.Error(), fmt.Sprint(tc.status)) {
			t.Fatalf("status %d returned %v, expected class %s", tc.status, err, tc.class)
		}
		if strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "rejected") {
			t.Fatalf("signed diagnostic for %d disclosed data or assumed rejection", tc.status)
		}
		if tc.status == 429 {
			if !errors.Is(err, ErrRateLimited) {
				t.Fatal("lost tool rate-limit marker")
			}
		} else if !strings.Contains(err.Error(), "withheld") ||
			!strings.Contains(err.Error(), tc.class) {
			t.Fatalf("signed diagnostic for %d lacks class or redaction notice", tc.status)
		}
	}
}
