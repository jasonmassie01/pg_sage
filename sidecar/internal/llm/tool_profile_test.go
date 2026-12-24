package llm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestToolProfilePinsSelectedClient(t *testing.T) {
	cfg := config.LLMConfig{Model: "o3", Auth: "api_key", Endpoint: "https://test.invalid/alias",
		APIKey: t.Name()}
	client := New(&cfg, noopLog)
	model, pin := client.ToolProfile()
	if model != cfg.Model || len(pin) != 64 || strings.Contains(pin, t.Name()) ||
		strings.Contains(pin, "invalid") {
		t.Fatalf("unexpected provider metadata %q %q", model, pin)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if name, got := client.ToolProfile(); name != model || got != pin {
				t.Errorf("unstable pin %q %q", name, got)
			}
		})
	}
	wg.Wait()
	next := cfg
	next.APIKey = t.Name() + "-rotated"
	client.Reconfigure(&next)
	if _, got := client.ToolProfile(); got != pin {
		t.Fatal("key rotation changed policy")
	}
	next.Endpoint = "https://second.invalid/alias"
	client.Reconfigure(&next)
	if _, got := client.ToolProfile(); got == pin {
		t.Fatal("same alias inherited another provider")
	}
	next.Endpoint = cfg.Endpoint
	next.TokenParameter = config.LLMTokenParameterMaxCompletionTokens
	client.Reconfigure(&next)
	if _, got := client.ToolProfile(); got == pin {
		t.Fatal("unbound wire settings")
	}
}

func TestToolOutputCapIncludesReasoningOnlyWhenRequested(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		model  string
		strict bool
		want   int
	}{
		{"o3", true, 64}, {"o3", false, 16448}, {"regular", true, 64}, {"regular", false, 64},
	} {
		opts := ToolOptions{MaxTokens: 64, IncludeReasoningInMax: tc.strict}
		if n := toolMaxTokens(tc.model, opts); n != tc.want {
			t.Errorf("wire %d %+v", n, tc)
		}
	}
	ts := newToolServer(t, toolReply("unused", nil, 33))
	for _, bad := range []ToolOptions{
		{IncludeReasoningInMax: true}, {IncludeReasoningInMax: true, MaxTokens: 2, ReasoningTokens: 5},
	} {
		_, err := toolClient(ts.srv.URL).ChatWithTools(context.Background(), userMsgs(), nil, bad)
		if !errors.Is(err, ErrInvalidToolRequest) || ts.calls.Load() != 0 {
			t.Fatalf("conflicting reasoning settings dispatched: %v hits=%d", err, ts.calls.Load())
		}
	}
}
