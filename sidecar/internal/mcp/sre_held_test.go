package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

// No shared state. The composed HTTP fixture covers repeated requests from
// different users, a real queue row, and the caller's next status arguments.
func TestSREHeldRequiresTheSameApproval(t *testing.T) {
	ctx := WithPrincipal(context.Background(), Principal{Actor: "token:one",
		Scopes: []Scope{ScopeRead, ScopePropose}})
	args := json.RawMessage(`{"database":"shop"}`)
	for _, tc := range []struct {
		state, database string
		id, nested      any
		want            bool
	}{
		{"requested", "shop", 17, 17, true},
		{"requested", "elsewhere", 17, 17, false},
		{"proposed", "shop", 17, 17, false},
		{"requested", "shop", nil, nil, false},
		{"requested", "shop", 0, 0, false},
		{"requested", "shop", -1, -1, false},
		{"requested", "shop", 17, 19, false},
		{"requested", "shop", "1.2", "1.2", false},
	} {
		held := map[string]any{"state": tc.state, "database": tc.database,
			"approval": map[string]any{"queue_id": tc.nested},
			"queue_id": tc.id, "requested_by": "mcp:token:one"}
		out := withHeldFields(ctx, "sre_request_execution", args, toolSuccess(held))
		got := objectMap(t, out["structuredContent"])
		if !tc.want {
			if got["handle"] != nil || got["status"] != nil || got["wait"] != nil {
				t.Fatalf("invalid approval advertised tracking: %+v", tc)
			}
			continue
		}
		if got["handle"] != "change_approval:17" ||
			objectMap(t, got["status"])["tool"] != toolGetRequestStatus {
			t.Fatalf("approval missing tracking: %+v", got)
		}
	}
}
