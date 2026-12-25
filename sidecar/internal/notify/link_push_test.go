package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/card"
)

func TestPagerPushPreservesDatabaseAndScope(t *testing.T) {
	c := &card.Card{Kind: card.Issue, ID: "incident:1", Database: "shop",
		Title: "A request is stuck", Todo: "Check the session."}
	d := new(Dispatcher)
	e := Event{Type: "finding_opened", Card: c, Data: map[string]any{"database": c.Database}}
	deliver := func(kind string) Event {
		return d.linkForDelivery(Channel{Type: kind}, e, time.UTC)
	}
	if page := deliver("pagerduty"); page.Subject != "shop: A request is stuck. Check the session." ||
		!strings.Contains(page.Body, "Open pg_sage, then Issues.") {
		t.Fatal("missing pager handoff", page)
	}
	if mail := deliver("email"); mail.Subject != c.Title {
		t.Fatal("changed mail subject", mail)
	}
	c.Database = strings.Repeat("á", 97)
	e.Data["database"] = c.Database
	if s := deliver("pagerduty").Subject; utf8.RuneCountInString(s) > card.MaxPush ||
		!strings.HasSuffix(s, "A request is stuck.") {
		t.Fatalf("long name displaced the title: %s", s)
	}
}
