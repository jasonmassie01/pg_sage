package mcp

import (
	"context"
	"testing"
)

// Validate the actual raw call before database binding collapses JSON names.
func TestPG19TruthAmbiguousToolTarget(t *testing.T) {
	for _, args := range []string{
		`{"brief":true,"target_major":18,"target_major":19}`,
		`{"target_major":19,"target_\u006dajor":18}`,
		`{"target_major":18,"TARGET_MAJOR":19}`,
		`{"brief":true,"brief":false,"target_major":19}`,
		`{"database":"orders","database":"orders","target_major":19}`,
	} {
		backend := &upgradeRecordingBackend{}
		server := NewServer(backend).WithDirectory(fleetOf("orders"))
		res := invoke(t, server, context.Background(), toolCall("upgrade_readiness", args))
		if res.Error.Code != codeInvalidParams || backend.calls != 0 {
			t.Errorf("ambiguous request %s: code=%d calls=%d", args, res.Error.Code, backend.calls)
		}
	}
}
