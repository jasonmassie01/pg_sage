package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

const runPath = "/api/v1/databases/orders/review/runs/"
const archivedID int64 = 9007199254740993

func historyFixture(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	if err := schema.MigrateConfigSchema(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err := p.Exec(ctx, `WITH runs AS (
 INSERT INTO sage.review_run(id,database_name,kind,rubric_version,status,finished_at)
 VALUES($1,'orders','review','v1','done',now()),($2,'orders','review','v1','done',now()),
 ($3,'billing','review','v1','done',now()),($4,'orders','grade','v1','done',now())
 RETURNING id,database_name
 ), old AS (
 INSERT INTO sage.review_investigation(run_id,database_name,profile,model,prompt,
 state,owner,lease_until,deadline,remaining_calls,remaining_tokens,report,reason)
 SELECT id,database_name,'review_telemetry_v1','test','v1','concluded','old',now(),
 now(),3,4,'{"analysis":{"source":"earlier"}}','archived' FROM runs WHERE id IN ($1,$3)
 RETURNING run_id
 )
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'discovery',1,'old','done','prior','{}',now() FROM old`,
		archivedID, archivedID+1, archivedID+2, archivedID+3)
	if err != nil {
		t.Fatal(err)
	}
	seed.Regression(t, p)
	cfg := config.DefaultConfig()
	cfg.Review.Enabled = true
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.DeepReview.ProposalsEnabled = true
	c := &coordinator.Coordinator{Pool: p, Database: "orders", Owner: "test", Config: cfg,
		Platform: "postgres", Version: "17"}
	if err = c.Run(ctx, rubric.Outcome{RunID: archivedID + 1}); err != nil {
		t.Fatal(err)
	}
	newer, err := coordinator.Latest(ctx, p, "orders")
	if err != nil || newer == nil || newer.RunID != archivedID+1 || newer.Plan == nil {
		t.Fatalf("missing newer linked investigation: %+v %v", newer, err)
	}
	if err = changeplan.NewStore(p).Reject(ctx, newer.Plan.PlanID, "newer only", 7); err != nil {
		t.Fatal(err)
	}
}

func TestReviewHistoryExactRead(t *testing.T) {
	p := auditPool(t, "history_read")
	historyFixture(t, p)
	h := reviewMux(t, p)
	code, grade := drillGet(t, h, "/api/v1/databases/orders/review/grade")
	var wrapper struct {
		Investigation json.RawMessage `json:"investigation"`
		Latest        struct {
			ID int64 `json:"id"`
		} `json:"latest"`
	}
	if code != 200 || json.Unmarshal(grade, &wrapper) != nil || wrapper.Latest.ID != archivedID+3 {
		t.Fatalf("missing later grade: %d %s", code, grade)
	}
	var wg sync.WaitGroup
	for _, id := range []int64{archivedID, archivedID + 1, archivedID + 2, archivedID + 3} {
		wg.Go(func() {
			text := strconv.FormatInt(id, 10)
			code, raw := drillGet(t, h, runPath+text)
			if id >= archivedID+2 {
				if code != 404 || bytes.Contains(raw, []byte("earlier")) {
					t.Errorf("foreign run or plain grade exposed %d: %d %s", id, code, raw)
				}
				return
			}
			if code != 200 {
				t.Errorf("read %d: %d %s", id, code, raw)
				return
			}
			checkHistoryBody(t, raw, wrapper.Investigation, id)
		})
	}
	wg.Wait()
	var idle bool
	err := p.QueryRow(t.Context(), `SELECT NOT EXISTS(SELECT FROM sage.review_view)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND NOT EXISTS(SELECT FROM sage.plan_approval)
 AND EXISTS(SELECT FROM sage.review_investigation WHERE run_id=$1
 AND revision=1 AND remaining_calls=3 AND state='concluded' AND remaining_tokens=4)`,
		archivedID).Scan(&idle)
	if err != nil || !idle {
		t.Fatalf("history read changed state: %t %v", idle, err)
	}
}

func checkHistoryBody(t *testing.T, raw, latest []byte, id int64) {
	t.Helper()
	var view coordinator.View
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &view) != nil || view.RunID != id || json.Unmarshal(raw, &fields) != nil ||
		string(fields["run_id_text"]) != fmt.Sprintf("%q", strconv.FormatInt(id, 10)) ||
		fields["latest"] != nil || fields["grade"] != nil || fields["viewed_at"] != nil {
		t.Errorf("identity or envelope mismatch for %d: %s", id, raw)
		return
	}
	if id == archivedID {
		if view.Plan != nil || len(view.Stages) != 1 || view.Stages[0].Reason != "prior" ||
			view.Reason != "archived" || !bytes.Contains(view.Report, []byte("earlier")) ||
			bytes.Contains(raw, []byte("newer only")) {
			t.Errorf("new result leaked into old report: %s", raw)
		}
		return
	}
	if view.Plan == nil || view.Plan.Status != "rejected" || view.Plan.Reason != "newer only" ||
		!bytes.Equal(bytes.TrimSpace(raw), latest) {
		t.Errorf("linked decision differs from the latest investigation: %s", raw)
	}
}

func TestReviewHistoryGrantsAndBoundaries(t *testing.T) {
	p := auditPool(t, "history_scope")
	id := seedInvestigation(t, p)
	src := &dbAuthzSource{}
	src.set(testViewerUser().ID, map[string]string{"orders": auth.RoleViewer})
	h := withDatabaseAuthz(&databaseAuthz{grants: src}, reviewMux(t, p))
	path := runPath + strconv.FormatInt(id, 10)
	code, body := drillGet(t, h, path)
	if code != 200 || !strings.Contains(string(body), "waiting_observation") ||
		bytes.Contains(body, []byte("run_id_text")) {
		t.Fatalf("authorized viewer lost the observation: %d %s", code, body)
	}
	checkInvestigation(t, p, id, "waiting_observation", "waiting", false)
	for _, text := range []string{"0", "-1", "+1", "01", "oops", "9223372036854775808"} {
		if code, _ = drillGet(t, h, runPath+text); code != 400 {
			t.Errorf("bad id %q = %d", text, code)
		}
	}
	if code, _ = drillGet(t, h, runPath+"9223372036854775807"); code != 404 {
		t.Errorf("missing MaxInt64 run returned %d", code)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != 401 {
		t.Errorf("unsigned read returned %d", w.Code)
	}
	src.set(testViewerUser().ID, map[string]string{"billing": auth.RoleViewer})
	if code, body = drillGet(t, h, path+"?database=billing"); code != 404 ||
		bytes.Contains(body, []byte("observation")) {
		t.Fatalf("revoked viewer got %d %s", code, body)
	}
	src.err = errors.New("private grant detail")
	if code, body = drillGet(t, h, path); code != 503 ||
		bytes.Contains(body, []byte("private grant")) {
		t.Fatalf("grant failure got %d %s", code, body)
	}
}

func TestReviewHistoryUnavailableAndMismatchedScope(t *testing.T) {
	p := auditPool(t, "history_errors")
	h := reviewMux(t, p)
	id := seedInvestigation(t, p)
	path := runPath + strconv.FormatInt(id, 10)
	for db, want := range map[string]int{"missing": 404, "offline": 503} {
		if code, _ := drillGet(t, h, strings.Replace(path, "orders", db, 1)); code != want {
			t.Errorf("database %s got %d", db, code)
		}
	}
	if _, err := p.Exec(t.Context(), `UPDATE sage.review_run SET database_name='billing'
  WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if code, raw := drillGet(t, h, path); code != 404 || bytes.Contains(raw, []byte("observation")) {
		t.Fatalf("run and investigation differ in scope: %d %s", code, raw)
	}
	_, err := p.Exec(t.Context(), "ALTER TABLE sage.review_investigation RENAME TO private_table")
	if err != nil {
		t.Fatal(err)
	}
	if code, raw := drillGet(t, h, path); code != 503 || bytes.Contains(raw, []byte("sage.")) {
		t.Fatalf("raw database failure: %d %s", code, raw)
	}
}

func TestReviewHistoryIDBoundary(t *testing.T) {
	for id, text := range map[int64]string{1<<53 - 1: "", 1 << 53: "9007199254740992"} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			p := auditPool(t, "history_boundary")
			_, err := p.Exec(t.Context(),
				"SELECT setval(pg_get_serial_sequence('sage.review_run','id'),$1,false)", id)
			if err != nil {
				t.Fatal(err)
			}
			if got := seedInvestigation(t, p); got != id {
				t.Fatalf("seeded %d, want %d", got, id)
			}
			v, err := coordinator.ByID(t.Context(), p, "orders", id)
			if err != nil || v == nil || v.RunID != id || v.RunIDText != text {
				t.Fatalf("ID representation = %+v, %v", v, err)
			}
			for _, bad := range []int64{0, -1} {
				v, err = coordinator.ByID(t.Context(), p, "orders", bad)
				if v != nil || err == nil || !strings.Contains(err.Error(), "positive") {
					t.Fatalf("nonpositive %d produced %+v, %v", bad, v, err)
				}
			}
			v, err = coordinator.ByID(t.Context(), p, "", id)
			if v != nil || err == nil || !strings.Contains(err.Error(), "database") {
				t.Fatalf("empty scope produced %+v, %v", v, err)
			}
		})
	}
	v, err := coordinator.ByID(t.Context(), nil, "orders", archivedID)
	if v != nil || err == nil || !strings.Contains(err.Error(), "database") {
		t.Fatalf("missing pool produced %+v, %v", v, err)
	}
}
