package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// One counter changes on the existing subscription. No new run, stage or
// observation can accidentally make this test pass for a broken counter.
func TestEventReviewCollectionProgressScoped(t *testing.T) {
	p := auditPool(t, "collection_event")
	seedCollectionEvent(t, p)
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Config: config.DatabaseConfig{Name: "orders"}, Status: &fleet.InstanceStatus{Connected: true}})
	src := &dbAuthzSource{}
	src.set(7, map[string]string{"orders": auth.RoleViewer})
	src.set(9, map[string]string{"billing": auth.RoleViewer})
	h := withDatabaseAuthz(&databaseAuthz{grants: src}, reviewMux(t, p))
	checkCollectionProgress(t, h, 0)

	b := NewEventBroker()
	events := scopedEventsMux(src, b, time.Minute)
	allowed := openScopedStream(t, events, b, dbViewer(7), 1)
	defer allowed.close()
	denied := openScopedStream(t, events, b, dbViewer(9), 2)
	defer denied.close()
	state := map[string]map[EventType]lastSeen{}
	poll := func() int64 {
		require.True(t, b.pollIfWatched(t.Context(), mgr, state))
		require.Contains(t, state["orders"], EventReview)
		return state["orders"][EventReview].writes
	}
	baseline := poll()
	updateAndCount(t, p, `SELECT pg_stat_get_tuples_updated('sage.review_view'::regclass)`,
		`UPDATE sage.review_view SET viewed_at=now() WHERE run_id=8 AND user_id=7`)
	require.Equal(t, baseline, poll(), "a read receipt caused a refresh")
	delta := updateAndCount(t, p,
		`SELECT pg_stat_get_tuples_updated('sage.review_collection'::regclass)`,
		`UPDATE sage.review_collection SET observed_hours=1,
 observed_until='2026-12-13T09:00:00Z' WHERE origin_run_id=8`)
	require.Equal(t, baseline+delta, poll())
	require.Equal(t, baseline+delta, poll(), "unchanged poll moved the mark")
	// The heartbeat arrives after every queued update on both streams.
	b.Publish(Event{Type: EventHeartbeat})
	body := allowed.waitFor(t, "event: heartbeat")
	require.Equal(t, 1, strings.Count(body, "event: review\n"), body)
	require.Contains(t, body, `"database":"orders"`)
	require.NotContains(t, body, `"payload"`)
	require.NotContains(t, denied.waitFor(t, "event: heartbeat"), "event: review")
	checkCollectionProgress(t, h, 1)
}

func seedCollectionEvent(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	c, err := p.Acquire(ctx)
	require.NoError(t, err)
	defer c.Release()
	_, err = c.Exec(ctx, `
 INSERT INTO sage.review_run(id,database_name,kind,rubric_version,status,finished_at)
 VALUES(8,'orders','review','v1','done',now());
 INSERT INTO sage.review_view(run_id,user_id) VALUES(8,7);
 INSERT INTO sage.review_investigation(run_id,database_name,profile,model,prompt,
   state,owner,lease_until,deadline,remaining_calls,remaining_tokens)
 VALUES(8,'orders','review_telemetry_v1','controlled','v1','waiting_observation','leader',
   now(),now()+interval '1 day',2,12);
 WITH sub AS (
   INSERT INTO sage.review_collection(origin_run_id,database_name,profile,target,expires_at)
   VALUES(8,'orders','review_telemetry_v1','query_regression',now()+interval '30 days')
   RETURNING *)
 INSERT INTO sage.review_observation(run_id,collection_id,profile,target,required_hours,
   state,started_at,expires_at,evidence)
 SELECT 8,origin_run_id,profile,target,2,'waiting_observation',started_at,expires_at,'{}'
 FROM sub`)
	require.NoError(t, err)
	require.NoError(t, testdb.FlushStats(ctx, c))
}

func updateAndCount(t *testing.T, p *pgxpool.Pool, counter, update string) int64 {
	t.Helper()
	ctx := t.Context()
	c, err := p.Acquire(ctx)
	require.NoError(t, err)
	defer c.Release()
	var before, after int64
	require.NoError(t, c.QueryRow(ctx, counter).Scan(&before))
	tag, err := c.Exec(ctx, update)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	require.NoError(t, testdb.ReportStats(ctx, c, counter+" > $1", update, before))
	require.NoError(t, c.QueryRow(ctx, counter).Scan(&after))
	require.Greater(t, after, before)
	return after - before
}

func checkCollectionProgress(t *testing.T, h http.Handler, hours int) {
	t.Helper()
	w := readGet(h, runPath+"8", dbViewer(7))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var run coordinator.View
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &run))
	require.Equal(t, int64(8), run.RunID)
	require.Equal(t, int64(1), run.Revision)
	require.Equal(t, "waiting_observation", run.State)
	require.NotNil(t, run.Observation)
	c := run.Observation.Collection
	require.NotNil(t, c)
	require.Equal(t, "8", c.ID)
	require.Equal(t, "collecting", c.State)
	require.Equal(t, hours, c.ObservedHours)
	if hours == 0 {
		require.Nil(t, c.ObservedUntil)
	} else {
		require.NotNil(t, c.ObservedUntil)
		require.Equal(t, "2026-12-13T09:00:00Z", c.ObservedUntil.UTC().Format(time.RFC3339))
	}
	hidden := readGet(h, runPath+"8", dbViewer(9))
	require.Equal(t, http.StatusNotFound, hidden.Code)
	require.NotContains(t, hidden.Body.String(), "observed_hours")
}
