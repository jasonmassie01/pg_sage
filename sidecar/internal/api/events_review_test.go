package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestEventReviewScopedInvalidation(t *testing.T) {
	src := &dbAuthzSource{}
	src.set(7, map[string]string{"orders": auth.RoleViewer})
	b := NewEventBroker()
	stream := openScopedStream(t, scopedEventsMux(src, b, time.Minute), b, dbViewer(7), 1)
	defer stream.close()
	for _, database := range []string{"billing", "", "orders"} {
		state := map[EventType]lastSeen{EventReview: mark(3, 0)}
		b.applyChangeSignature(database, state, changeSignature{EventReview: mark(4, 0)})
	}
	body := stream.waitFor(t, `"database":"orders"`)
	require.Equal(t, 1, strings.Count(body, "event: review\n"), body)
	require.NotContains(t, body, "billing")
	require.NotContains(t, body, `"payload"`)
}

// Only resources in the response should wake a review. In particular, the
// POST of a viewed receipt must not cause an extra refetch by every viewer.
func TestEventReviewResources(t *testing.T) {
	require.NotContains(t, changeSignatureSQL, "sage.review_view")
	for _, table := range []string{"review_run", "review_trigger", "review_investigation",
		"review_stage_run", "review_collection", "review_observation", "review_model_run",
		"review_proposal", "plan", "plan_step", "review_plan", "plan_event"} {
		rel := "to_regclass('sage." + table + "')"
		require.Contains(t, changeSignatureSQL, rel)
		for _, kind := range []string{"inserted", "updated", "deleted"} {
			counter := "pg_stat_get_tuples_" + kind + "(" + rel + ")"
			if n := strings.Count(changeSignatureSQL, counter); n != 1 {
				t.Fatalf("counter %s occurs %d times, want exactly one", counter, n)
			}
		}
	}
}

// A committed transition on a run older than the newest grade must wake
// the dashboard even though no id changed. The GET and the UI share a
// fixture so that a renamed wire field fails at the source.
func TestEventReviewTransitionAndHistoryWire(t *testing.T) {
	p := auditPool(t, "review_event")
	ctx := t.Context()
	_, err := p.Exec(ctx, `
 INSERT INTO sage.review_run(id,database_name,kind,rubric_version,status,finished_at)
 VALUES(8,'orders','review','v1','done',now()),(9,'orders','grade','v1','done',now());
 INSERT INTO sage.review_investigation(run_id,database_name,profile,model,prompt,
   state,owner,lease_until,deadline,remaining_calls,remaining_tokens)
 VALUES(8,'orders','review_telemetry_v1','controlled','v1','investigating','leader',
   now(),'2099-01-01T00:00:00Z',2,12);
 INSERT INTO sage.review_trigger(id,database_name,kind,dedupe_key,detail,fired_at,
   state,run_id,done_at)
 VALUES(7,'orders','pre_upgrade','wire','{"target_major":18,"method":"pg_upgrade"}',
   '2026-12-13T09:00:00Z','consumed',8,now())`)
	require.NoError(t, err)
	b := NewEventBroker()
	ch, cancel := b.Subscribe()
	defer cancel()
	state := map[EventType]lastSeen{}
	base, err := readChangeSignature(ctx, p)
	require.NoError(t, err)
	b.applyChangeSignature("orders", state, base)
	require.Empty(t, collectEvents(ch))

	pauseReviewAndFlush(t, p)
	changed, err := readChangeSignature(ctx, p)
	require.NoError(t, err)
	b.applyChangeSignature("orders", state, changed)
	got := collectEvents(ch)
	require.Len(t, got, 1)
	require.Equal(t, EventReview, got[0].Type)
	require.Equal(t, "orders", got[0].Database)
	require.Nil(t, got[0].Payload)
	b.applyChangeSignature("orders", state, changed)
	require.Empty(t, collectEvents(ch))
	checkReviewHistoryWire(t, p)
}

func pauseReviewAndFlush(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	conn, err := p.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	const updates = `SELECT pg_stat_get_tuples_updated('sage.review_investigation'::regclass)`
	const pause = `UPDATE sage.review_investigation SET state='waiting_operator',
 revision=2,reason='Paused by operator' WHERE run_id=8`
	var before int64
	require.NoError(t, conn.QueryRow(ctx, updates).Scan(&before))
	_, err = conn.Exec(ctx, pause)
	require.NoError(t, err)
	require.NoError(t, testdb.ReportStats(ctx, conn, updates+" > $1", pause, before))
}

func checkReviewHistoryWire(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	code, raw := drillGet(t, reviewMux(t, p), runPath+"8")
	require.Equal(t, 200, code, string(raw))
	want, err := os.ReadFile("../../web/src/test/reviewHold.json")
	require.NoError(t, err)
	// The shared fixture also exercises clients reading older responses.
	// Add the exact current handoff without using the production projection.
	var expected map[string]any
	require.NoError(t, json.Unmarshal(want, &expected))
	require.NotContains(t, expected, "handoff")
	expected["handoff"] = map[string]string{
		"database": "orders", "run_id": "8", "owner": "admin", "task": "review",
		"change": "held", "heading": "Decide whether to resume",
		"detail": "Review paused. Confirm the reason with the administrator who paused it " +
			"before resuming or cancelling in Latest review.",
		"missing": "Need two adjacent completed UTC hours, each with 10 or more calls and no reset.",
	}
	want, err = json.Marshal(expected)
	require.NoError(t, err)

	// pgx can return timestamptz in the reader's local zone.
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	normalize := func(obj map[string]any, key string) {
		v, err := time.Parse(time.RFC3339, obj[key].(string))
		require.NoError(t, err)
		obj[key] = v.UTC().Format(time.RFC3339)
	}
	normalize(got, "deadline")
	require.Len(t, got["why_now"], 1)
	normalize(got["why_now"].([]any)[0].(map[string]any), "fired_at")
	normalized, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(normalized))
}
