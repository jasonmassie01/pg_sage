package notify

import (
	"github.com/pg-sage/sidecar/internal/card"
	"strings"
	"sync"
	"testing"
)

func TestLinkFollowsCurrentBaseAndNeverLosesScope(t *testing.T) {
	d := new(Dispatcher)
	c := &card.Card{Kind: card.Issue, ID: "lock:shop:x", Database: "a&b c", Title: "Check a lock", Todo: "Review it."}
	e := Event{Type: "finding_opened", Card: c, Data: map[string]any{"database": c.Database}}
	b, err := encodeEvent(e)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := decodeEvent(b)
	if err != nil || ev.Card == nil || ev.Card.ID != c.ID {
		t.Fatalf("card round trip: %+v %v", ev, err)
	}
	before := d.forDelivery(Channel{}, ev)
	if strings.Contains(before.Body, "#/") || !strings.Contains(before.Body, "Review it.\nOpen pg_sage, then Issues.") {
		t.Fatal(before.Body)
	}
	d.SetPublicURL("https://sage.test/db/")
	got := d.forDelivery(Channel{}, ev)
	want := "https://sage.test/db/#/issue?database=a%26b+c&id=lock%3Ashop%3Ax"
	if !strings.Contains(got.Body, want) || ev.Body != "" {
		t.Fatalf("delivery %+v, original %+v", got, ev)
	}
	d.SetPublicURL("https://x:pass@evil")
	if strings.Contains(d.forDelivery(Channel{}, ev).Body, "http") {
		t.Fatal("retained an invalid URL")
	}
}
func TestConcurrentBases(t *testing.T) {
	d := new(Dispatcher)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.SetPublicURL("https://sage.test")
			if got := d.Link("changes", "12", "shop"); got != "https://sage.test/#/changes?database=shop&queue=12" {
				t.Errorf("bad link %s", got)
			}
		}()
	}
	wg.Wait()
}
