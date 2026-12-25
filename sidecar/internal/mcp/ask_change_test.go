package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentask"
)

func TestChangeAskRequiresOneTypedShapeAndReason(t *testing.T) {
	t.Parallel()
	called := 0
	s := NewServer(nil).WithChangeHandler(func(_ context.Context, a agentask.Submission) (
		agentask.Answer, error) {
		called++
		if a.Database != "db" || a.Actor != "mcp:tool" || a.Ask.IssueID != "15" {
			t.Fatalf("wrong request %+v", a)
		}
		return agentask.Answer{Verdict: "ask", State: "waiting", Handle: "change_approval:7"}, nil
	})
	ctx := WithPrincipal(context.Background(), Principal{Actor: "tool", Databases: []string{"db"}})
	for _, args := range []string{`{"change":{}}`, `{"change":{"kind":"bad"},"reason":"fix"}`,
		`{"database":"db","change":{"kind":"drop_index","object":"x"},"reason":"x"}`,
		`{"change":{"kind":"fix_issue","issue_id":15},"reason":"x","intent":{}}`} {
		if _, err := s.submitAsk(ctx, json.RawMessage(args)); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	good := `{"database":"db","change":{"kind":"fix_issue","issue_id":15},"reason":"slow read"}`
	out, err := s.submitAsk(ctx, json.RawMessage(good))
	if err != nil || called != 1 || out.(agentask.Answer).Handle != "change_approval:7" {
		t.Fatalf("result=%+v err=%v calls=%d", out, err, called)
	}
}

func TestKeyStatusIncludesOnlySupportedNextSteps(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"pending": "waiting", "verified": "done", "failed": "failed"} {
		out := statusResult(RequestQuery{Kind: "change_approval", ID: "9"}, record(in, "", "evidence", in != "pending"))
		coreStatus(out)
		data := out["structuredContent"].(map[string]any)
		if data["state"] != want || data["text"] != "evidence" {
			t.Fatalf("%+v", data)
		}
		if in == "pending" && data["next"].(map[string]any)["tool"] != "get_request_status" {
			t.Fatal("suggested a tool outside the core set")
		}
	}
}
