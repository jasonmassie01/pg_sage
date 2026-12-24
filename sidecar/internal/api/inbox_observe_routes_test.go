package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/inbox"
)

// Exercise the assembled HTTP reader against real fleet tables. No observed
// runtime or member connection is installed, even on a partial inventory.
func TestInboxObserveRoutesKeepRegistrationAndRole(t *testing.T) {
	p, _, mgr := observeMux(t)
	observeSeed(t, p, 2)
	reg := earned.NewRegistry(false)
	_ = inboxInstance(t, mgr, reg, "orders")
	h := inboxMux(mgr, reg, nil)
	admin := testAdminUser()
	for _, path := range []string{inboxPath, inboxPath + "/count"} {
		for _, suffix := range []string{"", "&database=all"} {
			res := readInbox(t, h, path+attentionQuery+suffix, admin)
			if res.Total != 2 || res.LowerBound || res.CountsByKind["advice"] != 2 {
				t.Fatalf("lost observer work at %s count=%d errors=%v", path, res.Total, res.Errors)
			}
			if path == inboxPath {
				assertObserveInbox(t, res)
			} else if res.Items != nil {
				t.Fatal("count included item details")
			}
		}
		for _, u := range []*auth.User{testOperatorUser(), testViewerUser()} {
			got := readInbox(t, h, path+attentionQuery, u)
			if got.Total != 0 || got.LowerBound {
				t.Fatalf("role %s included admin work", u.Role)
			}
		}
		for _, q := range []string{"?kinds=advice", attentionQuery + "&database=orders"} {
			if got := readInbox(t, h, path+q, admin); got.Total != 0 || got.LowerBound {
				t.Fatalf("filtered or legacy read included observer work at %s", path+q)
			}
		}
	}
	if mgr.InstanceCount() != 1 {
		t.Fatal("reading the inbox started an observed runtime")
	}
}

func assertObserveInbox(t *testing.T, res inboxResult) {
	t.Helper()
	seen := map[string]bool{}
	for _, row := range res.Items {
		a, _ := row["attention"].(map[string]any)
		id, _ := a["registration_id"].(string)
		data, err := json.Marshal(row)
		if err != nil || a["category"] != "observe_only" || a["owner"] != "admin" ||
			row["database"] != "member-"+id || row["kind"] != "advice" ||
			row["actionable"] != false || row["handle"] != nil ||
			row["href"] != "#/manage-databases?tab=discovered&registration_id="+id {
			t.Fatal("observe-only identity, role or navigation changed")
		}
		for _, secret := range []string{"PRIVATE", "never-open", "old-owner", "current-team",
			"agent:builder", "private-user"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("observe-only work disclosed metadata")
			}
		}
		seen[id] = true
	}
	if len(res.Items) != 2 || !seen["1"] || !seen["2"] {
		t.Fatal("duplicate or missing observe-only registrations")
	}
}

func TestInboxObserveRoutesFailClosedWithoutPollutingGauge(t *testing.T) {
	p, _, mgr := observeMux(t)
	observeSeed(t, p, 2)
	h := inboxMux(mgr, nil, nil)
	admin := testAdminUser()
	readInbox(t, h, inboxPath, admin)
	before, _ := inbox.Snapshot()
	_ = readInbox(t, h, inboxPath+"?attention=true", admin)
	if after, _ := inbox.Snapshot(); before["advice"] != 0 || after["advice"] != 0 {
		t.Fatal("administrator-only work changed the ordinary public gauge")
	}
	const offline = `ALTER TABLE sage.observe_sweeps RENAME TO offline_sweeps`
	if _, err := p.Exec(t.Context(), offline); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{inboxPath, inboxPath + "/count"} {
		got := readInbox(t, h, path+attentionQuery, admin)
		if !got.LowerBound || got.Total != 0 || len(got.Errors) != 1 {
			t.Fatalf("observer read failure lost at %s: %+v", path, got.Errors)
		}
		unauthorized := readInbox(t, h, path+attentionQuery, testViewerUser())
		if unauthorized.LowerBound || len(unauthorized.Errors) != 0 {
			t.Fatal("viewer could detect administrator-only read failure")
		}
	}
}
