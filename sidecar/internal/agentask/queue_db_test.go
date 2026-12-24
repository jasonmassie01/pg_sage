//go:build cgo

package agentask

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

type askGate struct{ policy.Gate }

func (askGate) Authorize(_ context.Context, r policy.ActionRequest) policy.Decision {
	if r.Contract.ActionType == "create_index_concurrently" && strings.HasPrefix(r.SQL, "CREATE INDEX CONCURRENTLY ") {
		return policy.Decision{Verdict: policy.VerdictQueueApproval}
	}
	return policy.Decision{Verdict: policy.VerdictBlocked}
}

func TestConcurrentIndexAsksUseOneRealQueueItem(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("ask_orders_%d", time.Now().UnixNano())
	if _, err = pool.Exec(ctx, "CREATE TABLE public."+table+" (id bigint, client int)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, "DROP TABLE public."+table); err != nil {
			t.Error(err)
		}
	}()
	s := Submission{Ask: Ask{Kind: "add_index", DDL: "CREATE INDEX ON public." + table + " (client)"},
		Reason: "order lookup", Actor: "mcp:" + table, Database: "dev", Pool: pool, Gate: askGate{}}
	answers := make([]Answer, 4)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answer, e := Submit(ctx, s)
			if e != nil {
				t.Error(e)
			}
			answers[i] = answer
		}()
	}
	wg.Wait()
	for _, a := range answers {
		if a.Verdict != "ask" || a.Handle == "" || a.Handle != answers[0].Handle || a.State != "waiting" {
			t.Errorf("concurrent answer: %+v", a)
		}
	}
	checkAnswer(t, pool, s.Actor)
}

func checkAnswer(t *testing.T, pool *pgxpool.Pool, actor string) {
	t.Helper()
	ctx := context.Background()
	var n int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM sage.action_queue q JOIN sage.findings f
 ON f.id=q.finding_id WHERE q.proposed_by=$1 AND f.category='agent_ask'
 AND q.status='pending' AND q.rollback_sql LIKE 'DROP INDEX CONCURRENTLY %'`, actor).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("queue: %d %v", n, err)
	}
	_, err = pool.Exec(ctx, `WITH q AS (DELETE FROM sage.action_queue WHERE proposed_by=$1
 RETURNING finding_id) DELETE FROM sage.findings WHERE id IN(SELECT finding_id FROM q)
 AND category='agent_ask'`, actor)
	if err != nil {
		t.Error(err)
	}
}
