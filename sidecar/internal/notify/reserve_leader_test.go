package notify

import (
	"context"
	"testing"
	"time"
)

func TestOfflineSenderNeedsRecordedLeadership(t *testing.T) {
	dir := t.TempDir()
	book, _, _ := reserveForTest(t, dir, "demo key")
	if book.WasLeader() {
		t.Fatal("unknown lease is not authority")
	}
	book.RememberLeader(true)
	if err := book.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	d := NewDispatcherWithStore(nil, func(string, string, ...any) {})
	loaded, err := d.InstallReserve(dir, "demo key", "test")
	if err != nil || !loaded.WasLeader() {
		t.Fatal("lost lease", err)
	}
	sink := new(emergencySink)
	d.RegisterSender(sink)
	loaded.RememberLeader(false)
	if !loaded.QueueNotice(reserveEvent("shop"), nil) {
		t.Fatal("lost page")
	}
	loaded.Flush(context.Background(), time.Now())
	if len(sink.got) != 0 {
		t.Fatal("follower sent a page")
	}
	loaded.RememberLeader(true)
	loaded.Flush(context.Background(), time.Now())
	if len(sink.got) != 1 {
		t.Fatal("leader missed page")
	}
}
