package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInitialSummaryLimitsAndScope(t *testing.T) {
	s := InitialStatus{Databases: []string{"shop", "billing"}}
	for i := 0; i < 7; i++ {
		e := FindingOpenedEvent(fmt.Sprintf("issue %d", i), "", "shop", "row", fmt.Sprint(i), "critical")
		s.Open = append(s.Open, e)
	}
	first := summaryMessage(s)
	if !strings.Contains(first.Body, "issue 4") || strings.Contains(first.Body, "issue 5") ||
		!strings.Contains(first.Body, "and 2 more") {
		t.Fatal(first.Body)
	}
	b, err := encodeEvent(first)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeEvent(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := channelEvent(Channel{Databases: []string{"shop"}}, loaded); ok {
		t.Fatal("channel narrowed, stale fleet summary allowed")
	}
	if got, ok := channelEvent(Channel{Databases: s.Databases}, loaded); !ok || got.Body != first.Body {
		t.Fatalf("same scope: %v %+v", ok, got)
	}
	waiting := summaryMessage(InitialStatus{Partial: true})
	if strings.Contains(waiting.Body, "No open") || !strings.Contains(waiting.Body, "still waiting") {
		t.Fatal(waiting.Body)
	}
}

func TestFirstSummaryDatabaseRaceAndClose(t *testing.T) {
	o, _ := newOutboxDB(t, 200, 200)
	ctx := context.Background()
	_, err := o.pool.Exec(ctx, `INSERT INTO sage.notification_rules
 (channel_id,event,min_severity,enabled,delivery_class)
 VALUES ($1,'class:page','info',true,'page')`, o.ch)
	if err != nil {
		t.Fatal(err)
	}
	ev := FindingOpenedEvent("No space", "", "orders", "disk", "x", "critical")
	status := InitialStatus{Databases: []string{"orders"}, Open: []Event{ev}}
	dest := summaryTarget{id: o.ch, kind: "slack", databases: []string{}}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := o.store.queueSummary(ctx, dest, status, o.clock.Now()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	n := o.count(t, `SELECT count(*) FROM sage.notification_outbox WHERE channel_id=$1`)
	if n != 1 {
		t.Fatalf("%d summary rows", n)
	}
	d := o.dispatcher(t)
	if sent, err := d.DrainOutbox(ctx); err != nil || sent.Sent != 1 {
		t.Fatalf("summary %+v %v", sent, err)
	}
	o.clock.now = o.clock.Now().Add(time.Minute)
	close := FindingResolvedEvent("No space", "orders", "disk", "x", "critical")
	result, err := d.Submit(ctx, close)
	if err != nil || result.Enqueued != 1 {
		t.Fatalf("close %+v %v", result, err)
	}
	if sent, err := d.DrainOutbox(ctx); err != nil || sent.Sent != 1 {
		t.Fatalf("close %+v %v", sent, err)
	}
}
