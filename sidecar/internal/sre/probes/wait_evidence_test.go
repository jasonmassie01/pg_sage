package probes

import (
	"strings"
	"testing"
)

// No shared references. Decode a whole poll or leave its verdict unknown.
// The catalog represents active, non-waiting backends as CPU with an empty
// event. An unmodeled class is still evidence of measured activity.
func TestSignalEvidenceWaitRows(t *testing.T) {
	valid := Row{"wait_event_type": "CPU", "wait_event": "", "backends": int64(1)}
	other := Row{"wait_event_type": "NewType", "wait_event": "NewMode", "backends": int64(2)}
	if got, err := WaitGroups(m6Result(LWLockWaits, valid, other)); err != nil ||
		len(got) != 2 || got[0].Type != "CPU" || got[1].Event != "NewMode" {
		t.Fatalf("valid CPU and future class: %v %v", got, err)
	}
	for name, bad := range map[string]Row{
		"missing type":      {"wait_event": "WALWrite", "backends": int64(8)},
		"missing event":     {"wait_event_type": "LWLock", "backends": int64(8)},
		"wrong type":        {"wait_event_type": 8, "wait_event": "WALWrite", "backends": int64(8)},
		"wrong event":       {"wait_event_type": "Buffer", "wait_event": 8, "backends": int64(1)},
		"empty event":       {"wait_event_type": "LWLock", "wait_event": "", "backends": int64(8)},
		"zero backends":     {"wait_event_type": "CPU", "wait_event": "", "backends": int64(0)},
		"negative backends": {"wait_event_type": "CPU", "wait_event": "", "backends": int64(-1)},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := WaitGroups(m6Result(LWLockWaits, valid, bad))
			if err == nil || !strings.Contains(err.Error(), "row 2") || got != nil {
				t.Fatalf("malformed poll was partly accepted: %v %v", got, err)
			}
		})
	}
}
