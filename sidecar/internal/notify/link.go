package notify

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/config"
)

// Keep the base on the dispatcher. In particular, a pending delivery uses
// the current address, never the one in effect when an issue opened.
func (d *Dispatcher) SetPublicURL(value string) {
	base, err := config.PublicURL(value)
	if err != nil {
		base = ""
	}
	d.policyMu.Lock()
	changed := d.publicURL != base
	d.publicURL = base
	d.policyMu.Unlock()
	if changed && d.reserve != nil {
		RoutesChanged()
	}
}

func (d *Dispatcher) address() string {
	d.policyMu.RLock()
	defer d.policyMu.RUnlock()
	return d.publicURL
}

func (d *Dispatcher) Link(page, id, database string) string {
	return appLink(d.address(), page, id, database)
}

func appLink(base, page, id, db string) string {
	if base == "" || db == "" {
		return ""
	}
	q := url.Values{"database": {db}}
	switch page {
	case "issue":
		if id != "" {
			q.Set("id", id)
		} else {
			page = "issues"
		}
	case "changes":
		if id != "" {
			q.Set("queue", id)
		}
	case "home":
		page = ""
	case "issues", "notifications":
	default:
		return ""
	}
	return base + "/#/" + page + "?" + q.Encode()
}

func WhereToLook(page string) string {
	switch page {
	case "changes":
		return "Open pg_sage, then Changes."
	case "home":
		return "Open pg_sage, then Inbox."
	case "notifications":
		return "Open pg_sage, then Notifications."
	default:
		return "Open pg_sage, then Issues."
	}
}

// ApprovalFragment remains the relative CLI target. External chat replies
// have no implicit server and instead name the app and queue item.
func ApprovalFragment(queueID int) string {
	return fmt.Sprintf("#/inbox?kind=change_approval&queue=%d", queueID)
}

// MuteLink is a relative path. Delivery must prepend the configured base.
func MuteLink(database string, c Class) string {
	q := url.Values{"mute": {database}}
	if c != "" {
		q.Set("class", string(c))
	}
	return "#/notifications?" + q.Encode()
}

func destination(e Event) (string, string) {
	if e.Card != nil {
		switch e.Card.Kind {
		case card.Issue:
			return "issue", e.Card.ID
		case card.Change:
			return "changes", e.Card.ID
		case card.Setup:
			return "home", ""
		default:
			return "issues", ""
		}
	}
	switch e.Type {
	case "finding_opened", "finding_critical", "finding_resolved", "incident_detected",
		"incident_resolved", "incident_escalated":
		return "issues", ""
	case "approval_needed", "approval_outcome":
		if id, ok := e.Data["queue_id"]; ok {
			return "changes", fmt.Sprint(id)
		}
		return "changes", ""
	case EventDigestReady, "summary":
		return "home", ""
	}
	return "", ""
}

func (d *Dispatcher) linkForDelivery(ch Channel, e Event, zone *time.Location) Event {
	page, id := destination(e)
	if page == "" {
		return e
	}
	db, _ := e.Data["database"].(string)
	if e.Card != nil {
		if db != "" && db != e.Card.Database {
			return e
		}
		c := *e.Card
		db = c.Database
		c.Buttons = nil
		if reminder, _ := e.Data["reminder"].(bool); !reminder {
			e.Subject = c.Title
			if ch.Type == "pagerduty" {
				e.Subject = card.Push(c, zone)
			}
		}
		e.Body = card.Home(c, zone)
	}
	base := d.address()
	if base == "" && ch.Type == "teams" {
		// A legacy Teams address applies only to this channel.
		if v, err := config.PublicURL(ch.Config["dashboard_url"]); err == nil {
			base = v
		}
	}
	link := appLink(base, page, id, db)
	if link == "" {
		link = WhereToLook(page)
	}
	if _, batch := e.Data["ask_batch"]; batch {
		footer := WhereToLook("notifications")
		if base != "" && db != "" {
			footer = base + "/" + MuteLink(db, ClassAsk)
		}
		link += "\nMute this class: " + footer
	}
	if weekly, _ := e.Data["weekly_note"].(bool); weekly {
		switch ch.Type {
		case "slack", "teams", "telegram":
			e.Body = TruncateRunes(e.Body, 1450)
		}
	}
	e.Body = strings.TrimSpace(e.Body + "\n" + link)
	return e
}
