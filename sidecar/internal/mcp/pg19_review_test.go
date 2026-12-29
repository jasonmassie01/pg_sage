package mcp

import (
	"context"
	"testing"
)

// Parsing is stateless. Omission alone requests the newest major.
func TestPG19ReviewMCPBriefRejectsNullOrZero(t *testing.T) {
	for _, value := range []string{"0", "null", "-1", "20", `"19"`, "19.5"} {
		b := &upgradeRecordingBackend{}
		srv := NewServer(b).WithDirectory(fleetOf("orders"))
		args := `{"brief":true,"target_major":` + value + "}"
		resp := invoke(t, srv, context.Background(), toolCall("upgrade_readiness", args))
		if resp.Error.Code != codeInvalidParams || b.calls != 0 {
			t.Errorf("target %s: code=%d backend calls=%d", value, resp.Error.Code, b.calls)
		}
	}
	for args, want := range map[string]int{
		`{"brief":true}`: 0, `{"brief":true,"target_major":19}`: 19,
	} {
		b := &upgradeRecordingBackend{}
		srv := NewServer(b).WithDirectory(fleetOf("orders"))
		resp := invoke(t, srv, context.Background(), toolCall("upgrade_readiness", args))
		if resp.Error.Code != 0 || b.calls != 1 || b.last.TargetMajor != want || !b.last.Brief {
			t.Errorf("target %s: backend calls=%d request=%+v error=%+v", args, b.calls, b.last,
				resp.Error)
		}
	}
}
