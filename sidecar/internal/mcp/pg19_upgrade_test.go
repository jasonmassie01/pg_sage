package mcp

import (
	"context"
	"testing"
)

// The transport records calls. The real SQL and near-EOL monitor run in upgradecheck.
// No shared state between calls or workers. Each request uses the same viewer identity.
func TestPG19UpgradeReadinessToolBoundaries(t *testing.T) {
	backend := &upgradeRecordingBackend{}
	server := NewServer(backend).WithDirectory(fleetOf("orders"))
	viewer := WithPrincipal(context.Background(), Principal{Actor: "user:3", Role: "viewer"})
	for _, arg := range []string{
		`{"target_major":20}`, `{"brief":true,"target_major":20}`,
		`{"target_major":19,"method":"missing"}`, `{"target_major":"19"}`,
	} {
		res := invoke(t, server, viewer, toolCall("upgrade_readiness", arg))
		if res.Error.Code != codeInvalidParams || backend.calls != 0 {
			t.Fatalf("%s reached the backend or lacked a parameter error: %+v", arg, res.Error)
		}
	}
	for i, arg := range []string{
		`{"target_major":19,"method":"logical"}`,
		`{"brief":true,"target_major":19,"method":"logical"}`,
	} {
		res := invoke(t, server, viewer, toolCall("upgrade_readiness", arg))
		if res.Error.Code != 0 || backend.calls != i+1 || backend.database != "orders" ||
			backend.last.TargetMajor != 19 || backend.last.Brief != (i == 1) ||
			backend.last.Method != "logical" {
			t.Fatalf("%s routed as %+v, error %+v", arg, backend.last, res.Error)
		}
	}
}
