package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestPlanShowsSameHomeSentenceWithoutChangingItsExitStatus(t *testing.T) {
	f, url := statusSidecar(t, "inbox_empty.json", "plans_empty.json", "actions_empty.json")
	f.on(t, "GET /api/v1/inbox", 200, `{"items":[],"home_sentence":"Check urgent issues on shop."}`)
	code, out, msg := runCLIAt(t, url, "", "plan", "--database", "shop")
	if code != 0 || msg != "" || strings.TrimSpace(out) != "Check urgent issues on shop." {
		t.Fatalf("unexpected plan summary %d, %q, %q", code, out, msg)
	}
	if len(f.requests("GET")) != 3 || len(f.requests("POST")) != 0 {
		t.Fatalf("unexpected plan work %d", len(f.requests("GET")))
	}
}

// A status run takes one immutable Home projection from the scoped inbox.
func TestCLIPlanEmptyInboxKeepsHomeSeverity(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  int
	}{
		{"watching", statusExitClear},
		{"issues", statusExitClear},
		{"act_now", statusExitNeedsPerson},
		{"cant_tell", statusExitError},
		{"unreachable", statusExitError},
		{"stopped", statusExitError},
		{"no_data", statusExitError},
		{"future-state", statusExitError},
	} {
		t.Run(tc.state, func(t *testing.T) {
			raw := fmt.Sprintf(`{"items":[],"home_sentence":"Check orders.","home_state":%q}`, tc.state)
			_, url := statusSidecar(t, raw, "plans_empty.json", "actions_empty.json")
			code, out, stderr := runCLIAt(t, url, "", "plan")
			if code != tc.want || strings.TrimSpace(out) != "Check orders." {
				t.Fatalf("exit %d, want %d, output %q, error %q", code, tc.want, out, stderr)
			}
			code, out, _ = runCLIAt(t, url, "", "plan", "--json")
			var status planStatus
			if err := json.Unmarshal([]byte(out), &status); err != nil || status.HomeState != tc.state ||
				status.NeedsPerson != (tc.want == statusExitNeedsPerson) || code != tc.want {
				t.Fatalf("exit %d, JSON %q", code, out)
			}
		})
	}
}

func TestCLIPlanRefusesMalformedHome(t *testing.T) {
	for _, raw := range []string{
		`{"items":[],"home_state":null,"home_sentence":"No update."}`,
		`{"items":[],"home_state":false,"home_sentence":"No update."}`,
		`{"items":[],"home_state":"","home_sentence":"No update."}`,
		`{"items":[],"home_state":"watching","home_sentence":"  "}`,
		`{"items":[],"home_state":"watching"}`,
	} {
		_, url := statusSidecar(t, raw, "plans_empty.json", "actions_empty.json")
		code, out, stderr := runCLIAt(t, url, "", "plan")
		if code != statusExitError || out != "" || !strings.Contains(stderr, "Home") {
			t.Fatalf("exit %d, output %q, error %q", code, out, stderr)
		}
	}
}
