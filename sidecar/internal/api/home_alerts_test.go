package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/reach"
	"github.com/pg-sage/sidecar/internal/signalid"
	"github.com/pg-sage/sidecar/internal/urgency"
)

// A SELECT 1 can succeed before the session middleware stops answering
// 503. Readiness must not advertise that sign-in is available yet.
func TestReadyStaysUnavailableUntilSessionAccessReturns(t *testing.T) {
	pool := new(pgxpool.Pool)
	watch := new(reach.Probe)
	defer reach.Bind(pool, watch)()
	at := time.Now()
	watch.Observe(at, at, reach.Timeout)
	watch.Observe(at, at, reach.Timeout)
	probe := routerReadiness(config.DefaultConfig(), nil, RuntimeDeps{SessionPool: pool})
	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()
	NewReadinessHandler(probe).ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"control_db":"unreachable"`) {
		t.Fatalf("early readiness %d %s", w.Code, w.Body)
	}
	watch.Observe(at.Add(time.Second), at.Add(time.Second), "")
	w = httptest.NewRecorder()
	reachabilityHandler(pool).ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"ok"`) {
		t.Fatalf("no return to sign-in %d %s", w.Code, w.Body)
	}
}

func TestHomeKeepsTheBlockedCountWithoutShowingProcessNumbers(t *testing.T) {
	for n, want := range map[int]string{1: "1 session is blocked", 4: "4 sessions are blocked"} {
		source := cases.SourceFinding{ID: "45", DatabaseName: "shop", Category: "lock_chain",
			ObjectType: "lock", ObjectIdentifier: "pid:998", Title: "PID 998 blocks work",
			Severity: cases.SeverityCritical, Detail: map[string]any{"total_blocked": float64(n)}}
		v := issueCard(cases.ProjectFinding(source, nil))
		if v.Title != want || v.Urgency != urgency.Now || v.Object != "" {
			t.Fatalf("session consequence lost: %+v", v)
		}
		if _, ok := source.Detail["urgency"]; ok {
			t.Fatal("presentation mutated the stored finding")
		}
	}
}

func TestHomeCallsOutBlockedSessionsOnlyForLiveEvidence(t *testing.T) {
	i := cases.SourceIncident{ID: "1", DatabaseName: "shop", RootCause: "A lock",
		Severity: cases.SeverityWarning, SignalIDs: []string{signalid.LockContention},
		DetectedAt: time.Now()}
	row := cases.ProjectIncident(i)
	view := issueCard(row)
	if err := card.Validate(view); err != nil || view.Urgency != urgency.Now ||
		!strings.Contains(view.Title, "sessions are blocked") || !strings.Contains(view.Todo, "session") {
		t.Fatalf("missing lock consequence %+v %v", view, err)
	}
	i.ResolvedAt = &i.DetectedAt
	if c := issueCard(cases.ProjectIncident(i)); strings.Contains(c.Title, "sessions are blocked") {
		t.Fatal("alarm after recovery", c)
	}
	i.ResolvedAt = nil
	i.SignalIDs = []string{signalid.SRELWLockContention}
	if c := issueCard(cases.ProjectIncident(i)); strings.Contains(c.Title, "sessions are blocked") {
		t.Fatal("internal latch confused with lock blockers", c)
	}
}
