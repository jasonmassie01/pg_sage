package api

import (
	"testing"
	"time"
)

func TestWhyRecordedProtectsPrivacyAndDoesNotInferYes(t *testing.T) {
	empty := explainRecorded(recordedDecision{})
	if empty.Sentence == "" || empty.QueueID != 0 || empty.Reason != "not_evaluated" {
		t.Fatalf("empty %+v", empty)
	}
	unknown := explainRecorded(recordedDecision{ID: 3, Reason: "SELECT password", Verdict: "blocked"})
	if unknown.Reason == "SELECT password" || unknown.Sentence == "" {
		t.Fatalf("exposed unrecognized detail: %+v", unknown)
	}
	pending := explainRecorded(recordedDecision{QueueID: 12, Status: "pending"})
	if pending.QueueID != 12 || pending.Reason != "approval_required" {
		t.Fatalf("%+v", pending)
	}
	now := time.Now().UTC()
	wait := explainRecorded(recordedDecision{Status: "scheduled", Until: &now})
	if wait.WaitUntil == nil || !wait.WaitUntil.Equal(now) || wait.Reason != "scheduled" {
		t.Fatalf("lost wait: %+v", wait)
	}
}
