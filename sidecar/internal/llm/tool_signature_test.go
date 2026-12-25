package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const sampleSignature = "opaque/part+one=="

func signedReply(value any) func(http.ResponseWriter) {
	fn := fnCall("a", "get_evidence", `{"id":"E1"}`)
	fn["extra_content"] = map[string]any{
		"google": map[string]any{"thought_signature": value, "private": "ignore-me"},
		"other":  "ignore-me",
	}
	return toolReply("", []map[string]any{fn, fnCall("b", "get_evidence", `{"id":"E2"}`)}, 73)
}

func signedTurn(t *testing.T, c *Client) []Message {
	t.Helper()
	r, err := c.ChatWithTools(t.Context(), userMsgs(), evidenceTools, ToolOptions{MaxTokens: 128})
	if err != nil || len(r.ToolCalls) != 2 || r.ToolCalls[0].ID != "a" || r.ToolCalls[1].ID != "b" {
		t.Fatalf("expected two tool calls, got %d and %v", len(r.ToolCalls), err)
	}
	msgs := append(userMsgs(), Message{Role: "assistant", ToolCalls: r.ToolCalls},
		Message{Role: "tool", ToolCallID: "a", Content: "2"},
		Message{Role: "tool", ToolCallID: "b", Content: "3"})
	b, err := json.Marshal(msgs)
	if err != nil || strings.Contains(string(b)+fmt.Sprintf("%+v", r), sampleSignature) ||
		strings.Contains(string(b), "ignore-me") {
		t.Fatal("opaque signature or extra fields appeared in a public result")
	}
	return msgs
}

func TestToolSignatureRoundTrip(t *testing.T) {
	ts := newToolServer(t, signedReply(sampleSignature), toolReply("done", nil, 19))
	c := toolClient(ts.srv.URL)
	msgs := signedTurn(t, c)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.ChatWithTools(t.Context(), msgs, evidenceTools, ToolOptions{MaxTokens: 128})
			if err != nil || r.Content != "done" || r.Tokens != 19 {
				t.Errorf("signed result %q, tokens %d, err %v", r.Content, r.Tokens, err)
			}
		}()
	}
	wg.Wait()
	if ts.calls.Load() != 3 || c.TokensUsedToday() != 111 {
		t.Fatalf("calls %d tokens %d", ts.calls.Load(), c.TokensUsedToday())
	}
	for i := 1; i <= 2; i++ {
		m := ts.body(i)["messages"].([]any)[2].(map[string]any)
		tc := m["tool_calls"].([]any)
		got, err := json.Marshal(tc[0].(map[string]any)["extra_content"])
		_, other := tc[1].(map[string]any)["extra_content"]
		if err != nil || other ||
			string(got) != `{"google":{"thought_signature":"opaque/part+one=="}}` {
			t.Error("wrong signature, unrelated fields or metadata moved to another call")
		}
	}
}

func TestToolSignatureBoundToCallAndClient(t *testing.T) {
	ts := newToolServer(t, signedReply(sampleSignature))
	c := toolClient(ts.srv.URL)
	msgs := signedTurn(t, c)
	refuse := func(client *Client) {
		t.Helper()
		_, err := client.ChatWithTools(t.Context(), msgs, evidenceTools, ToolOptions{MaxTokens: 128})
		if !errors.Is(err, ErrInvalidToolRequest) || ts.calls.Load() != 1 {
			t.Fatalf("expected local refusal, got %v after %d requests", err, ts.calls.Load())
		}
	}
	refuse(toolClient(ts.srv.URL))
	tc := &msgs[2].ToolCalls[0]
	before := *tc
	tc.ID = "changed"
	refuse(c)
	*tc = before
	tc.Name = "other"
	refuse(c)
	*tc = before
	tc.Arguments = json.RawMessage(`{}`)
	refuse(c)
	*tc = before
	cfg, _ := c.configSnapshot()
	c.Reconfigure(&cfg)
	refuse(c)
}

func TestToolSignatureBounds(t *testing.T) {
	for _, n := range []int{0, 65536, 65537} {
		ts := newToolServer(t, signedReply(strings.Repeat("x", n)), toolReply("done", nil, 1))
		c := toolClient(ts.srv.URL)
		opts := ToolOptions{MaxTokens: 64}
		if n > 65536 {
			_, err := c.ChatWithTools(t.Context(), userMsgs(), evidenceTools, opts)
			if !errors.Is(err, ErrMalformedToolCall) || c.TokensUsedToday() != 73 {
				t.Fatalf("overlong field: %v, billed %d", err, c.TokensUsedToday())
			}
			continue
		}
		r, err := c.ChatWithTools(t.Context(), signedTurn(t, c), evidenceTools, opts)
		if err != nil || r.Content != "done" || ts.calls.Load() != 2 {
			t.Fatalf("length %d: content %q, err %v", n, r.Content, err)
		}
		b, err := json.Marshal(ts.body(1))
		if err != nil || strings.Contains(string(b), "extra_content") != (n > 0) ||
			strings.Contains(string(b), "ignore-me") {
			t.Errorf("unexpected replay fields at length %d", n)
		}
	}
}

func TestToolSignatureProviderEcho(t *testing.T) {
	ts := newToolServer(t, signedReply(sampleSignature), func(w http.ResponseWriter) {
		http.Error(w, "bad input "+sampleSignature, 400)
	})
	c := toolClient(ts.srv.URL)
	msgs := signedTurn(t, c)
	_, err := c.ChatWithTools(t.Context(), msgs, evidenceTools, ToolOptions{MaxTokens: 128})
	if !errors.Is(err, ErrRequestRejected) || strings.Contains(err.Error(), sampleSignature) ||
		ErrorClass(err) != "caller" || c.TokensUsedToday() != 73 {
		t.Fatal("provider rejection missing or echoed private metadata")
	}
}

func TestToolSignatureInvalidShape(t *testing.T) {
	ts := newToolServer(t, signedReply(3))
	c := toolClient(ts.srv.URL)
	got, err := c.ChatWithTools(t.Context(), userMsgs(), evidenceTools, ToolOptions{MaxTokens: 128})
	if !errors.Is(err, ErrMalformedToolCall) || got.Tokens != 73 || len(got.ToolCalls) != 0 ||
		c.TokensUsedToday() != 73 {
		t.Fatalf("invalid provider metadata produced %d calls or lost usage", len(got.ToolCalls))
	}
}

func TestToolSignatureRejectsRedirect(t *testing.T) {
	other := newToolServer(t, toolReply("redirected", nil, 2))
	ts := newToolServer(t, signedReply(sampleSignature), func(w http.ResponseWriter) {
		w.Header().Set("Location", other.srv.URL+"/chat/completions")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	c := toolClient(ts.srv.URL)
	msgs := signedTurn(t, c)
	got, err := c.ChatWithTools(t.Context(), msgs, evidenceTools, ToolOptions{MaxTokens: 128})
	if err == nil || got.Content != "" || other.calls.Load() != 0 || ts.calls.Load() != 2 ||
		c.TokensUsedToday() != 73 {
		t.Fatal("signed request followed a redirect or lost usage")
	}
}

func TestToolSignatureShapeCorrection(t *testing.T) {
	ts := newToolServer(t, signedReply(sampleSignature), func(w http.ResponseWriter) {
		http.Error(w, "use max_completion_tokens instead of max_tokens "+sampleSignature, 400)
	}, toolReply("accepted", nil, 11))
	c := toolClient(ts.srv.URL)
	msgs := signedTurn(t, c)
	got, err := c.ChatWithTools(t.Context(), msgs, evidenceTools, ToolOptions{MaxTokens: 128})
	if err != nil || got.Content != "accepted" || ts.calls.Load() != 3 || c.TokensUsedToday() != 84 {
		t.Fatalf("signature broke provider format correction, attempts=%d", ts.calls.Load())
	}
	b, err := json.Marshal(ts.body(2))
	if err != nil || !strings.Contains(string(b), sampleSignature) ||
		ts.body(2)["max_completion_tokens"] != float64(128) || ts.body(2)["max_tokens"] != nil {
		t.Fatal("lost signature or token cap during format correction")
	}
}
