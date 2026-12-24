package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

func seedInvestigation(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id := seededRunID(t, rubric.NewStore(pool))
	_, err := pool.Exec(context.Background(), `WITH added AS(
  INSERT INTO sage.review_investigation(run_id,database_name,profile,model,prompt,
   state,owner,lease_until,deadline,next_wake,remaining_calls,remaining_tokens)
  VALUES($1,'orders','review_telemetry_v1','controlled','v1','waiting_observation',
   'leader',now(),now()+interval '1 day',now()+interval '1 hour',2,12)
  RETURNING run_id)
 INSERT INTO sage.review_observation(run_id,profile,target,required_hours,state,
  expires_at,evidence) SELECT run_id,'review_telemetry_v1','query 7',2,'waiting',
   now()+interval '1 day','{}' FROM added`, id)
	if err != nil {
		t.Fatal(err)
	}
	seedGrade(t, rubric.NewStore(pool), nil)
	return id
}

func TestInvestigationReadIndependentOfGradeAndSharedWithMCP(t *testing.T) {
	pool := auditPool(t, "review_investigation")
	id := seedInvestigation(t, pool)
	h := reviewMux(t, pool)
	code, raw := drillGet(t, h, "/api/v1/databases/orders/review/grade")
	var got reviewGradeResponse
	if code != 200 || json.Unmarshal(raw, &got) != nil || got.Latest == nil || got.Latest.ID == id ||
		got.Investigation == nil || got.Investigation.RunID != id ||
		got.Investigation.Observation == nil ||
		got.Investigation.Observation.RequiredHours != 2 || got.Investigation.RemainingCalls != 2 {
		t.Fatalf("grade response: %d %s", code, raw)
	}
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Config: config.DatabaseConfig{Name: "orders"}, Status: &fleet.InstanceStatus{Connected: true}})
	m, err := ReviewGradeMCP(mgr).ReviewGrade(context.Background(),
		mcp.ReviewGradeRequest{Database: "orders"})
	body, ok := m.(reviewGradeResponse)
	if err != nil || !ok || body.Investigation == nil || body.Investigation.RunID != id {
		t.Fatalf("MCP lost investigation: %+v %v", m, err)
	}
}

func TestInvestigationControlRequiresAdminAndCurrentState(t *testing.T) {
	pool := auditPool(t, "review_controls")
	id := seedInvestigation(t, pool)
	h := reviewMux(t, pool)
	path := fmt.Sprintf("/api/v1/databases/orders/review/runs/%d/", id)
	if code, _ := gatePost(t, h, path+"cancel", testOperatorUser()); code != http.StatusForbidden {
		t.Fatalf("operator cancellation status %d", code)
	}
	if code, _ := gatePost(t, h, path+"resume", testViewerUser()); code != http.StatusForbidden {
		t.Fatalf("viewer resume status %d", code)
	}
	for _, tc := range []struct {
		url    string
		status int
	}{
		{"/api/v1/databases/orders/review/runs/0/cancel", 400},
		{"/api/v1/databases/unknown/review/runs/1/cancel", 404},
		{path + "resume", 200},
	} {
		code, reply := gatePost(t, h, tc.url, testAdminUser())
		if code != tc.status {
			t.Fatalf("%s yielded %d %s", tc.url, code, reply)
		}
	}
	checkInvestigation(t, pool, id, "waiting_observation", "waiting", true)
	outcomes := make(chan int, 2)
	for range 2 {
		go func() {
			code, _ := gatePost(t, h, path+"cancel", testAdminUser())
			outcomes <- code
		}()
	}
	one, two := <-outcomes, <-outcomes
	if min(one, two) != 200 || max(one, two) != 409 {
		t.Fatalf("cancellations: %d and %d", one, two)
	}
	checkInvestigation(t, pool, id, "cancelled", "cancelled", false)
	if code, _ := gatePost(t, h, path+"resume", testAdminUser()); code != 409 {
		t.Fatalf("revived cancelled investigation: %d", code)
	}
}

func checkInvestigation(t *testing.T, p *pgxpool.Pool, id int64, inv, obs string, due bool) {
	t.Helper()
	var ok bool
	err := p.QueryRow(context.Background(), `SELECT i.state=$2 AND o.state=$3
  AND COALESCE(i.next_wake<=now(),false)=$4 AND i.remaining_calls=2
  FROM sage.review_investigation i JOIN sage.review_observation o USING(run_id)
  WHERE i.run_id=$1`, id, inv, obs, due).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("state after control: %v %v", ok, err)
	}
}
