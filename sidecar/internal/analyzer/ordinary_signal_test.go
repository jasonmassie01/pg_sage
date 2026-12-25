package analyzer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

func signalRootForTest() LockChain {
	now := time.Now().UTC().Truncate(time.Microsecond)
	return LockChain{
		RootBlockerPID: 2147483301, RootBlockerState: "active",
		RootBlockerApp: "client", RootBlockerQuery: "SELECT 1",
		RootBlockerSince:        now.Add(-time.Hour),
		RootBlockerBackendStart: now.Add(-2 * time.Hour),
		RootBlockerQueryID:      9007199254740992, TotalBlocked: 11,
	}
}

// Publishing the same command to the same PID must not preserve an approval
// for a new query. Large query IDs must remain distinct through JSON and PG.
func TestOrdinarySignalFindingRevisions(t *testing.T) {
	a, pool, s := recAnalyzer(t)
	ctx := context.Background()
	root := signalRootForTest()
	publish := func() recommendation.Recommendation {
		t.Helper()
		f := buildActionableFinding(root, baseLockChainConfig())
		if err := a.finalizeCycle(ctx, []Finding{f}, nil); err != nil {
			t.Fatal(err)
		}
		return onlyRecommendation(t, s, a.databaseName)
	}
	rec := publish()
	queue := pendingSignalReview(t, a, rec, root.RootBlockerPID)
	root.TotalBlocked++
	if unchanged := publish(); unchanged.Revision != 1 || unchanged.ContentHash != rec.ContentHash {
		t.Fatal("a change in waiter count invalidated approval")
	}
	root.RootBlockerQueryID++
	got := publish()
	if *got.FindingID != *rec.FindingID || got.Revision != 2 || got.ContentHash == rec.ContentHash {
		t.Fatalf("same SQL with changed int64 query id kept old authority, revision %d", got.Revision)
	}
	root.RootBlockerSince = root.RootBlockerSince.Add(time.Microsecond)
	if got = publish(); got.Revision != 3 {
		t.Fatalf("new statement kept revision %d", got.Revision)
	}
	root.RootBlockerBackendStart = root.RootBlockerBackendStart.Add(time.Microsecond)
	if got = publish(); got.Revision != 4 {
		t.Fatalf("PID reuse kept revision %d", got.Revision)
	}
	var status, generation string
	err := pool.QueryRow(ctx, `SELECT q.status,f.detail->>'signal_generation'
		FROM sage.action_queue q JOIN sage.findings f ON f.id=q.finding_id
		WHERE q.id=$1`, queue).Scan(&status, &generation)
	if err != nil || status != "superseded" || generation == "" {
		t.Fatalf("queue %s, generation present %t, err %v", status, generation != "", err)
	}
	revs, err := s.Revisions(ctx, got.ID)
	if err != nil || len(revs) != 4 || revs[3].Preconditions["signal_generation"] != generation ||
		revs[3].ActionRisk != "moderate" {
		t.Fatalf("wrong binding or cancel tier: %v", err)
	}
}

func pendingSignalReview(t *testing.T, a *Analyzer,
	rec recommendation.Recommendation, pid int) int {
	t.Helper()
	var queue int
	err := a.pool.QueryRow(t.Context(), `INSERT INTO sage.action_queue
		(finding_id, proposed_sql, action_risk, recommendation_id,
		 recommendation_revision, content_hash)
		VALUES ($1, $2, 'moderate', $3, 1, $4) RETURNING id`,
		*rec.FindingID, fmt.Sprintf("SELECT pg_cancel_backend(%d);", pid),
		rec.ID, rec.ContentHash).Scan(&queue)
	if err != nil {
		t.Fatal(err)
	}
	return queue
}

func TestOrdinarySignalUnverifiedTargetsStayAdvisory(t *testing.T) {
	a, pool, s := recAnalyzer(t)
	root := signalRootForTest()
	root.RootBlockerState = "idle in transaction"
	idle := buildActionableFinding(root, baseLockChainConfig())
	root.RootBlockerPID++
	root.RootBlockerState = "active"
	root.RootBlockerBackendStart = time.Time{}
	missing := buildActionableFinding(root, baseLockChainConfig())
	leak := ruleConnectionLeaks([]LeakedConn{{PID: 2147483303, AppName: "client"}})[0]
	ctx := context.Background()
	items := []Finding{idle, missing, leak}
	if err := a.finalizeCycle(ctx, items, nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range items {
		var sql, note string
		var pinned bool
		err := pool.QueryRow(ctx, `SELECT COALESCE(recommended_sql,''), recommendation,
			detail ? 'signal_generation' FROM sage.findings WHERE category=$1
			AND object_identifier=$2 AND status='open'`, f.Category, f.ObjectIdentifier).
			Scan(&sql, &note, &pinned)
		if err != nil || sql != "" || pinned || !strings.Contains(strings.ToLower(note), "review") {
			t.Errorf("%s became executable or lacked review guidance, err %v", f.Category, err)
		}
	}
	list, err := s.List(ctx, recommendation.ListFilter{DatabaseName: a.databaseName})
	if err != nil || len(list) != 0 {
		t.Fatalf("unsafe proposals %d, err %v", len(list), err)
	}
}

func TestOrdinarySignalPublishedRiskAndOwnership(t *testing.T) {
	c := signalRootForTest()
	f := buildActionableFinding(c, baseLockChainConfig())
	f.Category = "runaway_query"
	f.Title = "old tracker title"
	f.Detail["state"] = "terminated"
	f.RecommendedSQL = fmt.Sprintf("SELECT pg_terminate_backend(%d);", c.RootBlockerPID)
	published := bindOrdinarySignals("orders", []Finding{f})
	got := published[0]
	if got.ActionRisk != "high" || got.Detail["signal_generation"] == nil ||
		got.Detail["state"] != "awaiting_review" || !strings.Contains(got.Title, "review") ||
		!strings.Contains(got.Recommendation, "disconnects") {
		t.Fatal("operator not warned of the real effect of termination")
	}
	if f.Detail["state"] != "terminated" || f.Detail["signal_generation"] != nil {
		t.Fatal("publishing mutated the detector observation")
	}
}
