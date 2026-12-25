package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestGroupedReachNeverLeaksOtherDatabases(t *testing.T) {
	e := reserveEvent("all")
	e = GroupReach(e, "shared:5432", []string{"shop", "restricted"})
	if !strings.Contains(e.Subject, "2 databases") || !strings.Contains(e.Body, "restricted") {
		t.Fatal(e)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var restored Event
	if err := json.Unmarshal(payload, &restored); err != nil {
		t.Fatal(err)
	}
	if _, ok := channelEvent(Channel{Databases: []string{"other"}}, restored); ok {
		t.Fatal("scope bypass")
	}
	b, _, sink := reserveForTest(t, "", "")
	if !b.QueueNotice(restored, nil) {
		t.Fatal("missing allowed destination")
	}
	if _, ok := b.dispatch.PendingReach("restricted"); !ok {
		t.Fatal("lost member before restart")
	}
	b.Flush(context.Background(), time.Now())
	if len(sink.got) != 1 {
		t.Fatal(sink.got)
	}
	sent, err := json.Marshal(sink.got[0])
	if err != nil || strings.Contains(string(sent), "restricted") || !strings.Contains(string(sent), "shop") {
		t.Fatalf("leaked other database: %s", sent)
	}
	restored.Resolve = true
	restored.Type = "incident_resolved"
	b.QueueNotice(restored, nil)
	b.Flush(context.Background(), time.Now())
	if len(sink.got) != 2 || !sink.got[1].Resolve || sink.got[1].DedupKey != sink.got[0].DedupKey {
		t.Fatalf("bad recovery: %+v", sink.got)
	}
}
