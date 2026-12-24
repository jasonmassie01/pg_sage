package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/urgency"
)

func viewStatus(name string) fleet.DatabaseStatus {
	return fleet.DatabaseStatus{Name: name, Status: &fleet.InstanceStatus{
		Connected: true, CollectionFreshness: "fresh", AnalyzerLastRun: time.Now(),
	}}
}

func TestHomeScopeBeforeRanking(t *testing.T) {
	for _, scope := range []string{"shop", "all", "absent"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			billing, shop := viewStatus("billing"), viewStatus("shop")
			billing.Status.IncidentsCritical = 1
			shop.Status.Connected = false
			got := homeOverview([]fleet.DatabaseStatus{shop, billing}, scope)
			switch scope {
			case "shop":
				if got.State != "unreachable" || len(got.Databases) != 1 ||
					strings.Contains(got.Sentence, "billing") {
					t.Fatalf("wrong scope %+v", got)
				}
			case "all":
				if got.State != "act_now" || got.Databases[0].Name != "billing" ||
					got.Databases[1].State != "unreachable" {
					t.Fatalf("wrong order %+v", got)
				}
			default:
				if got.State != "no_data" || len(got.Databases) != 0 {
					t.Fatalf("scope leak %+v", got)
				}
			}
		})
	}
}

func TestHomeEvidenceGaps(t *testing.T) {
	r := viewStatus("shop")
	r.EmergencyStopUnknown = true
	if d := homeDatabase(r); d.Stopped != nil || d.State != "cant_tell" {
		t.Fatalf("invented stop %+v", d)
	}
	r.EmergencyStopUnknown = false
	r.Status.IncidentsCritical = -1
	if d := homeDatabase(r); d.State != "cant_tell" {
		t.Fatalf("unknown incidents %+v", d)
	}
	r.Status.IncidentsCritical = 0
	r.Status.FindingsCritical = 3
	if d := homeDatabase(r); d.State != "act_now" || d.Count != 3 {
		t.Fatalf("critical issues missing %+v", d)
	}
	r.Status = nil
	if d := homeDatabase(r); d.State != "cant_tell" {
		t.Fatalf("no status %+v", d)
	}
}

func operatorIssue(db, name string) cases.Case {
	return cases.ProjectFinding(cases.SourceFinding{
		ID: "8", DatabaseName: db, Category: "duplicate_index",
		Title: "Two indexes", ObjectIdentifier: name, ObjectType: "index",
		Severity: cases.SeverityCritical,
		Detail: map[string]any{"table": "orders", "urgency": "tidy", "drop_index": name,
			"keep_index": "retained"},
	}, nil)
}

func TestIssueWordsDoNotGrantPermission(t *testing.T) {
	item := operatorIssue("one&two", "lost\nindex")
	c := issueCard(item)
	if err := card.Validate(c); err != nil {
		t.Fatal(err)
	}
	if c.Urgency != urgency.Tidy || !strings.Contains(c.Title, "orders") ||
		strings.Contains(c.Names, "\n") || !strings.Contains(c.Names, "retained") {
		t.Fatalf("wrong title, urgency or name %+v", c)
	}
	if len(c.Buttons) != 1 || c.Buttons[0].Do != "open" ||
		!strings.Contains(c.Buttons[0].Href, "database=one%26two") || len(c.Details.SQL) > 0 {
		t.Fatalf("unsafe navigation or invented SQL %+v", c)
	}
	delete(item.Evidence[0].Detail, "keep_index")
	if bad := issueCard(item); bad.Names != "" || strings.Contains(bad.Title, "{") {
		t.Fatalf("unverified keeper %+v", bad)
	}
}

func TestIssuesLiteralSearchAndCursor(t *testing.T) {
	rows := []cases.Case{operatorIssue("one", "A%"), operatorIssue("one", "B'")}
	q := url.Values{"limit": {"1"}}
	got, err := issuesPage(rows, q)
	if err != nil || len(got.Issues) != 1 || got.Next == "" || got.Total != 2 {
		t.Fatalf("first page %+v %v", got, err)
	}
	q.Set("after", got.Next)
	next, err := issuesPage(append([]cases.Case{operatorIssue("one", "0")}, rows...), q)
	if err != nil || len(next.Issues) != 1 || next.Issues[0].ID != rows[1].ID {
		t.Fatalf("page crossed the anchor %+v %v", next, err)
	}
	q.Del("after")
	q.Set("q", "%")
	filtered, err := issuesPage(rows, q)
	if err != nil || filtered.Total != 1 || filtered.Issues[0].ID != rows[0].ID {
		t.Fatalf("literal percent %+v %v", filtered, err)
	}
}

func TestInvalidOperatorQueries(t *testing.T) {
	for _, params := range []string{"q=" + strings.Repeat("a", 201), "limit=0", "q=a&q=b",
		"limit=101", "limit=x", "after=absent", "urgency=x"} {
		q, _ := url.ParseQuery(params)
		if _, err := issuesPage(nil, q); err == nil {
			t.Errorf("accepted %q", params)
		}
	}
	for _, query := range []string{"", "database=all&id=x", "database=x&finding=-1",
		"database=x&id=finding:x:y&finding=1", "database=x&id=bad", "database=x&id=x&id=y"} {
		w := httptest.NewRecorder()
		issueHandler(nil)(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 400 || !json.Valid(w.Body.Bytes()) {
			t.Errorf("bad query %q returned %d %q", query, w.Code, w.Body)
		}
	}
}
