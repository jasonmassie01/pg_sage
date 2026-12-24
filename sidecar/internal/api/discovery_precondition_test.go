package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
)

const linkedAction = "/api/v1/databases/discovered/9007199254740993/"

func postRegistration(h http.Handler, user *auth.User, action, query string) int {
	req := httptest.NewRequest("POST", linkedAction+action+query, strings.NewReader(`{"hours":24}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, withUser(req, user))
	return w.Code
}

type linkedState struct {
	member1, member2          time.Time
	adopted, events, enrolled int
}

func linkState(t *testing.T, p *pgxpool.Pool) linkedState {
	t.Helper()
	var r linkedState
	err := p.QueryRow(t.Context(), `SELECT
	 COALESCE((SELECT expires_at FROM sage.databases WHERE id=1),'epoch'),
	 COALESCE((SELECT expires_at FROM sage.databases WHERE id=2),'epoch'),
	 (SELECT count(*) FROM sage.databases WHERE adopted_at IS NOT NULL),
	 (SELECT count(*) FROM sage.config_audit
	    WHERE key IN ('fleet.discovery.adopted','fleet.discovery.extend')),
	 (SELECT count(*) FROM sage.discovered_databases WHERE status='enrolled')`).
		Scan(&r.member1, &r.member2, &r.adopted, &r.events, &r.enrolled)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDiscoveryCoverageActionPreconditions(t *testing.T) {
	p, h, _ := observeMux(t)
	observeSeed(t, p, 2)
	initial := linkState(t, p)
	if initial.enrolled != 2 || initial.adopted != 0 || initial.events != 0 {
		t.Fatal(initial)
	}
	for _, action := range []string{"adopt", "extend"} {
		for _, bad := range []string{"0", "-1", "", "1&registration_id=1", "2&registration_id=1",
			"2147483648", "01", "1;registration_id=2", "1%20OR%20TRUE", "%ZZ"} {
			code := postRegistration(h, testAdminUser(), action, "?registration_id="+bad)
			if code != 400 {
				t.Fatalf("%s malformed precondition %q: %d", action, bad, code)
			}
		}
		if code := postRegistration(h, testViewerUser(), action, "?registration_id=1"); code != 403 {
			t.Fatalf("%s viewer status %d", action, code)
		}
		if code := postRegistration(h, testAdminUser(), action, "?registration_id=2"); code != 409 {
			t.Fatalf("%s linked to the wrong row: %d", action, code)
		}
		if got := linkState(t, p); got != initial {
			t.Fatalf("%s changed a mismatched row: %+v", action, got)
		}
	}
	if code := postRegistration(h, testAdminUser(), "extend", "?registration_id=1"); code != 200 {
		t.Fatalf("matched extension: %d", code)
	}
	got := linkState(t, p)
	if got.events != 1 || got.enrolled != 2 || got.member2 != initial.member2 ||
		!got.member1.Equal(initial.member1.Add(24*time.Hour)) || got.adopted != 0 {
		t.Fatalf("extension affected another member: %+v", got)
	}
	if code := postRegistration(h, testAdminUser(), "adopt", "?registration_id=1"); code != 200 {
		t.Fatalf("matched adoption: %d", code)
	}
	got = linkState(t, p)
	if got.events != 2 || got.enrolled != 1 || got.member2 != initial.member2 ||
		got.member1.Unix() != 0 || got.adopted != 1 {
		t.Fatalf("adoption effects: %+v", got)
	}
	if code := postRegistration(h, testAdminUser(), "extend", "?registration_id=1"); code != 409 {
		t.Fatalf("accepted a stale click after adoption: %d", code)
	}
}

func TestDiscoveryCoverageActionRefusesEndpointDriftAndAmbiguity(t *testing.T) {
	p, h, _ := observeMux(t)
	observeSeed(t, p, 2)
	for _, change := range []string{
		`UPDATE sage.databases SET enabled=false WHERE id=1`,
		`UPDATE sage.databases SET enabled=true,host='replacement' WHERE id=1`,
		`UPDATE sage.databases SET host='never-open.invalid' WHERE id=1;
		 UPDATE sage.discovered_databases SET database_id=1 WHERE database_id=2`,
		`UPDATE sage.discovered_databases SET database_id=2 WHERE database_id=1`,
	} {
		if _, err := p.Exec(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		initial := linkState(t, p)
		for _, action := range []string{"extend", "adopt"} {
			if got := postRegistration(h, testAdminUser(), action, "?registration_id=1"); got != 409 {
				t.Fatalf("stale %s accepted after %s: %d", action, change, got)
			}
			if got := linkState(t, p); got != initial {
				t.Fatalf("changed a stale row: %+v", got)
			}
		}
	}
}

func TestDiscoveryCoverageActionWaitsForRelink(t *testing.T) {
	p, h, _ := observeMux(t)
	observeSeed(t, p, 2)
	snapshot := coverageGet(t, h, "&registration_id=1")
	if snapshot.Members[0].DiscoveryID != "9007199254740993" {
		t.Fatalf("bad snapshot %+v", snapshot)
	}
	initial := linkState(t, p)
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = tx.Exec(t.Context(), `UPDATE sage.discovered_databases SET database_id=2
		WHERE id=9007199254740993`)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan int, 2)
	for _, action := range []string{"extend", "adopt"} {
		go func() { results <- postRegistration(h, testAdminUser(), action, "?registration_id=1") }()
	}
	select {
	case code := <-results:
		t.Fatalf("bypassed the pending relink: %d", code)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := <-results; code != 409 {
			t.Errorf("concurrent click status %d", code)
		}
	}
	if got := linkState(t, p); got != initial {
		t.Fatalf("applied a stale action: %+v", got)
	}
}

func TestDiscoveryCoverageCurrentTTLAfterLegacyVisit(t *testing.T) {
	p, h, _ := observeMux(t)
	observeSeed(t, p, 1)
	read := func() time.Time {
		c := coverageGet(t, h, "&registration_id=1").Members[0]
		if c.DiscoveryID != "9007199254740993" || c.TTLState != "active" || c.ExpiresAt == nil {
			t.Fatalf("current expiry lost after a registration edit: %+v", c)
		}
		return *c.ExpiresAt
	}
	exp := read()
	if code := postRegistration(h, testAdminUser(), "extend", "?registration_id=1"); code != 200 {
		t.Fatalf("extend: %d", code)
	}
	if !read().Equal(exp.Add(24 * time.Hour)) {
		t.Fatal("extension missing on immediate refresh")
	}
	if code := postRegistration(h, testAdminUser(), "adopt", "?registration_id=1"); code != 200 {
		t.Fatalf("adopt: %d", code)
	}
	c := coverageGet(t, h, "&registration_id=1").Members[0]
	if c.TTLState != "adopted" || c.TTLReview || c.ExpiresAt != nil ||
		c.DiscoveryStatus != "adopted" || c.Status != "unknown" || c.SweptAt != nil ||
		c.ExposureFindings != nil || c.LastKnownExposureFindings != nil || !c.Limited {
		t.Fatalf("legacy measurement crossed an edit or hid adoption: %+v", c)
	}
}
