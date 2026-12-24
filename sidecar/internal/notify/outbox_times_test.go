package notify

import (
	"strings"
	"testing"
	"time"
)

// The outbox crosses a restart. Local delivery hints must not survive it.
func TestOutboxRedeliversWithoutAttemptTime(t *testing.T) {
	e := Event{Type: "approval_needed", Subject: "shop", sentAt: time.Unix(17, 0).UTC(),
		SkipChannels: map[int]bool{5: true}}
	raw, err := encodeEvent(e)
	if err != nil || strings.Contains(string(raw), "1970") || strings.Contains(string(raw), "SkipChannels") {
		t.Fatalf("persisted transient delivery state: %s (%v)", raw, err)
	}
	got, err := decodeEvent(raw)
	if err != nil || !got.sentAt.IsZero() || len(got.SkipChannels) != 0 || got.Subject != "shop" {
		t.Fatalf("could not resume the queued message: %v %v", got, err)
	}
}
