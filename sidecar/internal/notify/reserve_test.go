package notify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type emergencySink struct {
	sync.Mutex
	fail bool
	got  []Event
}

func (*emergencySink) Type() string { return "stub" }
func (s *emergencySink) Send(ctx context.Context, _ Channel, e Event) error {
	s.Lock()
	defer s.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded")
	}
	if s.fail {
		return errors.New("offline")
	}
	s.got = append(s.got, e)
	return nil
}

func reserveForTest(t *testing.T, dir, key string) (*Reserve, *MemoryStore, *emergencySink) {
	t.Helper()
	m := NewMemoryStore()
	id := m.AddChannel(Channel{Type: "stub", Enabled: true, Databases: []string{"shop"},
		Config: map[string]string{"url": "https://sink.invalid/private-token"}})
	m.AddRule(Rule{ChannelID: id, Event: "incident_detected", Enabled: true, MinSeverity: "critical"})
	sink := new(emergencySink)
	d := NewDispatcherWithStore(m, func(string, string, ...any) {})
	d.RegisterSender(sink)
	book, err := d.InstallReserve(dir, key, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = book.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return book, m, sink
}

func reserveEvent(db string) Event {
	return Event{Type: "incident_detected", Severity: "critical", DedupKey: "down",
		Subject: "Cannot reach " + db, Data: map[string]any{"database": db}}
}

func TestOfflineRoutesStaySealedAndScopedAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	b, _, sink := reserveForTest(t, dir, "demo key")
	ctx := context.Background()
	if b.QueueNotice(reserveEvent("other"), nil) {
		t.Fatal("wrong database")
	}
	e := reserveEvent("shop")
	e.Severity = "warning"
	if b.QueueNotice(e, nil) {
		t.Fatal("warning used emergency delivery")
	}
	e.Severity = "critical"
	if !b.QueueNotice(e, nil) || !b.QueueNotice(e, nil) {
		t.Fatal("did not accept urgent event")
	}
	now := time.Now()
	b.Flush(ctx, now)
	b.Flush(ctx, now.Add(time.Minute))
	if len(sink.got) != 1 {
		t.Fatal("not exactly one opening", sink.got)
	}
	for _, name := range []string{"routes.json", "open.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, "reach", name))
		if err != nil || strings.Contains(string(raw), "private-token") ||
			!strings.Contains(string(raw), "sage-enc:v1:") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	d := NewDispatcherWithStore(NewMemoryStore(), func(string, string, ...any) {})
	if _, err := d.InstallReserve(dir, "wrong", "test"); err == nil {
		t.Fatal("wrong key opened routes")
	}
	restarted, store, sent := reserveForTest(t, dir, "demo key")
	restarted.QueueNotice(e, nil)
	restarted.Flush(ctx, now.Add(2*time.Minute))
	if len(sent.got) != 0 {
		t.Fatal("duplicate after restart")
	}
	e.Resolve = true
	e.Type = "incident_resolved"
	if !restarted.QueueNotice(e, nil) {
		t.Fatal("lost original routes")
	}
	restarted.Flush(ctx, now.Add(3*time.Minute))
	if len(sent.got) != 1 || !sent.got[0].Resolve || len(store.Deliveries()) != 1 {
		t.Fatal("missing close or journal")
	}
}

func TestReserveRetriesAndInvalidation(t *testing.T) {
	b, m, sink := reserveForTest(t, "", "")
	ctx := context.Background()
	e := reserveEvent("shop")
	now := time.Now()
	sink.fail = true
	if !b.QueueNotice(e, nil) {
		t.Fatal("missing page")
	}
	b.Flush(ctx, now)
	sink.fail = false
	b.Flush(ctx, now.Add(29*time.Second))
	if len(sink.got) != 0 {
		t.Fatal("early retry")
	}
	b.Flush(ctx, now.Add(30*time.Second))
	if len(sink.got) != 1 || len(m.Deliveries()) != 1 {
		t.Fatal("failed retry")
	}
	RoutesChanged()
	if b.QueueNotice(reserveEvent("shop"), nil) {
		t.Fatal("using potentially revoked routes")
	}
	m.FailRules = errors.New("connection lost")
	if err := b.Refresh(ctx); err == nil {
		t.Fatal("refresh silently failed")
	}
}

func TestUrgentPageUsesBookWhenDatabaseRefusesRules(t *testing.T) {
	ctx := context.Background()
	b, m, sink := reserveForTest(t, "", "")
	e := reserveEvent("shop")
	m.FailRules = errors.New("connection lost")
	result, err := b.dispatch.Submit(ctx, e)
	if err != nil || result.Enqueued != 1 {
		t.Fatal(result, err)
	}
	b.Flush(ctx, time.Now())
	m.FailRules = nil
	if _, err = b.dispatch.Submit(ctx, e); err != nil {
		t.Fatal(err)
	}
	if len(sink.got) != 1 {
		t.Fatal("duplicate when database recovered")
	}
	e.Resolve = true
	e.Type = "incident_resolved"
	if _, err = b.dispatch.Submit(ctx, e); err != nil {
		t.Fatal(err)
	}
	b.Flush(ctx, time.Now())
	if len(sink.got) != 2 || !sink.got[1].Resolve {
		t.Fatal("missed close after recovery")
	}
}

func TestLastReachRecoveryRequiresAnExistingOpening(t *testing.T) {
	b, _, _ := reserveForTest(t, "", "")
	if _, ok := b.dispatch.PendingReach("shop"); ok {
		t.Fatal("fictitious outage")
	}
	e := reserveEvent("shop")
	e.DedupKey = "database_unreachable:shop"
	if !b.QueueNotice(e, nil) {
		t.Fatal("no opening")
	}
	if _, ok := b.dispatch.PendingReach("other"); ok {
		t.Fatal("cross database")
	}
	if found, ok := b.dispatch.PendingReach("shop"); !ok || found.Subject != e.Subject {
		t.Fatal(found)
	}
}

func TestLocalBookFailedReplacementRemovesOnlyItsTemporaryFile(t *testing.T) {
	b, err := openLocalBook(t.TempDir(), "demo key", "test")
	if err != nil {
		t.Fatal(err)
	}
	// An existing directory cannot be replaced with a file on any host.
	const target = "routes.json"
	if err := os.Mkdir(filepath.Join(b.dir, target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := b.save(target, []string{"strict"}); err == nil {
		t.Fatal("rename unexpectedly succeeded")
	}
	entries, err := os.ReadDir(b.dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != target || !entries[0].IsDir() {
		t.Fatalf("temporary file left over or destination lost: %v, %v", entries, err)
	}
}
