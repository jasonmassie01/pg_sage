package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const attentionQuery = "?kinds=advice&attention=true"

func seedUnrecorded(t *testing.T, pool *pgxpool.Pool, db string) {
	t.Helper()
	inboxExec(t, pool, `INSERT INTO sage.execution_attempt
  (id,database_name,effect_kind,state,finding_id,recommendation_id,content_hash,
   idempotency_key,operation,inverse,pre_state,started_at)
  OVERRIDING SYSTEM VALUE VALUES (9223372036854775807,$1,'finding',
  'executed_but_unrecorded',9007199254740993,9007199254740994,'PRIVATE_TEST_HASH',
  'PRIVATE_TEST_KEY','PRIVATE_TEST_OPERATION','PRIVATE_TEST_INVERSE',
  '{"secret":"PRIVATE_TEST_DETAIL"}',now()-interval '6 hours') RETURNING id`, db)
}

func seedAdminReview(t *testing.T, pool *pgxpool.Pool, db string) int64 {
	t.Helper()
	id := inboxExec(t, pool, `INSERT INTO sage.review_run
  (id, database_name, kind, rubric_version, status, finished_at)
  VALUES (9007199254740999,$1,'review','v1','done',now()) RETURNING id`, db)
	return inboxExec(t, pool, `INSERT INTO sage.review_investigation
  (run_id,database_name,profile,model,prompt,state,owner,lease_until,deadline,
   remaining_calls,remaining_tokens,physical_database,database_oid,reviewer_oid,
   history_id,reason,report)
 SELECT $1,$2,'review_telemetry_v1','model','PRIVATE_TEST_PROMPT',
  'waiting_operator','PRIVATE_TEST_OWNER',now(),now()+interval '2 hours',1,1,
  current_database(),d.oid,r.oid,0,'PRIVATE_TEST_REASON','{"secret":"PRIVATE_TEST_REPORT"}'
 FROM pg_database d,pg_roles r WHERE d.datname=current_database() AND r.rolname=current_user
 RETURNING run_id`, id, db)
}

func TestInboxAttentionOptInAndNeverDecidable(t *testing.T) {
	mgr, reg := fleet.NewManager(config.DefaultConfig()), earned.NewRegistry(false)
	p := inboxInstance(t, mgr, reg, "orders")
	seedUnrecorded(t, p, "orders")
	seedAdminReview(t, p, "orders")
	h := inboxMux(mgr, reg, nil)
	for _, q := range []string{"?kinds=advice", "?kinds=advice&attention=false",
		"?kinds=change_approval&attention=true"} {
		got := readInbox(t, h, inboxPath+q, testAdminUser())
		if got.Total != 0 || got.LowerBound || len(got.Items) != 0 {
			t.Fatalf("opt-in altered %s: total=%d errors=%v", q, got.Total, got.Errors)
		}
	}
	for _, u := range []*auth.User{testViewerUser(), testOperatorUser(), testAdminUser()} {
		got := readInbox(t, h, inboxPath+attentionQuery, u)
		if got.Total != 2 || got.LowerBound || len(got.Items) != 2 || got.CountsByKind["advice"] != 2 {
			t.Fatalf("%s count=%d errors=%v", u.Role, got.Total, got.Errors)
		}
		assertAttentionRows(t, got)
		count := readInbox(t, h, inboxPath+"/count"+attentionQuery, u)
		if count.Total != got.Total || count.CountsByKind["advice"] != 2 ||
			count.LowerBound || count.Items != nil {
			t.Fatalf("count mismatch for %s: %d", u.Role, count.Total)
		}
	}
	if n := inboxExec(t, p, `SELECT count(*) FROM sage.execution_attempt
   WHERE state='executed_but_unrecorded' AND action_id IS NULL`); n != 1 {
		t.Fatal("a read settled or retried a change")
	}
	if n := inboxExec(t, p, `SELECT count(*) FROM sage.review_investigation
   WHERE state='waiting_operator' AND revision=1`); n != 1 {
		t.Fatal("a read changed the approval authority")
	}
}

func assertAttentionRows(t *testing.T, got inboxResult) {
	t.Helper()
	for _, row := range got.Items {
		data, err := json.Marshal(row)
		if err != nil || strings.Contains(string(data), "PRIVATE_TEST_") ||
			row["kind"] != "advice" || row["database"] != "orders" || row["actionable"] != false ||
			row["handle"] != nil || row["class"] != nil || row["agent"] != nil || row["recovery"] != nil {
			t.Fatal("private, actionable or misclassified item")
		}
	}
	a, _ := got.Items[0]["attention"].(map[string]any)
	if a["category"] != "execution_uncertain" || a["owner"] != "operator" ||
		a["task"] != "recover" || a["change"] != "unknown" ||
		a["attempt_id"] != "9223372036854775807" || a["finding_id"] != "9007199254740993" ||
		a["recommendation_id"] != "9007199254740994" || a["state"] != "executed_but_unrecorded" ||
		a["effect_kind"] != "finding" ||
		got.Items[0]["href"] != "#/actions?tab=executed&database=orders" {
		t.Error("execution receipt, scope or uncertainty lost")
	}
	b, _ := got.Items[1]["attention"].(map[string]any)
	if b["category"] != "review_paused" || b["owner"] != "admin" || b["task"] != "review" ||
		b["change"] != "held" || b["run_id"] != "9007199254740999" ||
		got.Items[1]["href"] != "#/review?db=orders&run=9007199254740999" {
		t.Error("paused investigation must retain its own scoped review receipt")
	}
}

func TestInboxAttentionRejectAmbiguousOptIn(t *testing.T) {
	h := inboxMux(offlineFleet(), nil, nil)
	for _, suffix := range []string{"", "1", "yes", "false&attention=true", "true&attention=true"} {
		for _, route := range []string{inboxPath, inboxPath + "/count"} {
			code, _, body := inboxGet(t, h, route+"?attention="+suffix, testViewerUser())
			if code != http.StatusBadRequest || !strings.Contains(body, "attention") {
				t.Errorf("ambiguous opt-in accepted: %q %d", suffix, code)
			}
		}
	}
}

func TestInboxAttentionScopeAndFailedRead(t *testing.T) {
	mgr, reg := fleet.NewManager(config.DefaultConfig()), earned.NewRegistry(false)
	p, q := inboxInstance(t, mgr, reg, "orders"), inboxInstance(t, mgr, reg, "other")
	seedUnrecorded(t, p, "orders")
	seedUnrecorded(t, q, "other")
	seedAdminReview(t, q, "other")
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"orders": auth.RoleViewer})
	h := inboxMux(mgr, reg, src)
	both := readInbox(t, h, inboxPath+attentionQuery, testAdminUser())
	if both.Total != 3 || both.LowerBound || both.Items[0]["database"] == both.Items[1]["database"] {
		t.Fatalf("same local IDs on two databases were conflated, total=%d", both.Total)
	}
	const hide = `ALTER TABLE sage.execution_attempt RENAME TO hidden_attempt`
	if _, err := q.Exec(t.Context(), hide); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{inboxPath, inboxPath + "/count"} {
		got := readInbox(t, h, route+attentionQuery, dbOperator(2))
		if got.Total != 1 || got.LowerBound || len(got.Errors) != 0 {
			t.Fatalf("hidden member affected scoped result %s: %+v", route, got.Errors)
		}
		path := route + attentionQuery + "&database=other"
		if code, _, _ := inboxGet(t, h, path, dbOperator(2)); code != 404 {
			t.Fatalf("scoped reader could select another database: %d", code)
		}
		all := readInbox(t, h, route+attentionQuery, testAdminUser())
		if all.Total != 2 || !all.LowerBound || len(all.Errors) != 1 ||
			all.Errors[0]["database"] != "other" || all.Errors[0]["source"] != "advice" {
			t.Fatalf("one unread source lost good work or looked healthy: %d %v", all.Total, all.Errors)
		}
	}
}

func TestInboxAttentionCensusSafety(t *testing.T) {
	mgr, reg := fleet.NewManager(config.DefaultConfig()), earned.NewRegistry(false)
	_ = inboxInstance(t, mgr, reg, "orders")
	props := adviceProps()
	props[0].Owner = "PRIVATE_TEST_OWNER"
	props[0].Creator = "PRIVATE_TEST_CREATOR"
	mgr.SetCensus(inboxCensus{props: props})
	h := inboxMux(mgr, reg, nil)
	for _, route := range []string{inboxPath, inboxPath + "/count"} {
		code, out, body := inboxGet(t, h, route+attentionQuery, testViewerUser())
		if code != 200 || out["total"] != float64(1) || out["lower_bound"] != false ||
			strings.Contains(body, "branch-obs") || strings.Contains(body, "PRIVATE_TEST_") {
			t.Fatalf("opt-in retained unregistered member or personal details, code %d", code)
		}
	}
	ordinary := readInbox(t, h, inboxPath+"?kinds=advice", testAdminUser())
	if ordinary.Total != 2 || ordinary.LowerBound {
		t.Fatal("legacy fleet-wide census disappeared for an authorized administrator")
	}
}
