package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// CHG-05: the drop a rule proposes, the queue row the cycle writes and the
// approval of its card were only tested apart, each with hand-made input.
// Here the real rule writes the finding, the real cycle queues it and the
// real route approves it. unused_index is not in this table: its evidence
// needs a server that has kept its statistics for a day (see
// TestIndexDropApproval_UnusedIndexPassesTheRevisionCheck).
//
// No concurrent-access tests here: internal/executor covers two drops at a
// time.

const dropShopSQL = `CREATE TABLE public.orders (id bigint PRIMARY KEY, customer_id bigint,
  status text, total int);
 INSERT INTO public.orders SELECT g, g % 97, 's' || g % 5, g FROM generate_series(1, 5000) g;
 ANALYZE public.orders;`

// newDropFixture is a private database holding the example table and the
// indexes, with an executor that asks before each change.
func newDropFixture(t *testing.T, indexes string) *cardFixture {
	t.Helper()
	fx := newRecoveryExecutor(t)
	if _, err := fx.pool.Exec(t.Context(), dropShopSQL); err != nil {
		t.Fatal(err)
	}
	for _, sql := range strings.Split(indexes, ";") {
		if strings.TrimSpace(sql) == "" {
			continue
		}
		if _, err := fx.pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	fx.exec.WithActionStore(store.NewActionStore(fx.pool), "approval")
	return fx
}

// runRules collects and analyzes until the rules have an open finding of
// category on index.
func (fx *cardFixture) runRules(t *testing.T, category, index string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Collector.IntervalSeconds, cfg.Analyzer.IntervalSeconds = 1, 1
	cfg.Safety.CPUCeilingPct = 100
	var version int
	if err := fx.pool.QueryRow(t.Context(),
		"SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	quiet := func(string, string, ...any) {}
	coll := collector.New(fx.pool, cfg, version, quiet)
	a := analyzer.New(fx.pool, cfg, coll, nil, nil, nil, nil, quiet)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)
	go func() { coll.Run(ctx); done <- struct{}{} }()
	go func() { a.Run(ctx); done <- struct{}{} }()
	defer func() { cancel(); <-done; <-done }()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		err := fx.pool.QueryRow(ctx, `SELECT f.id, f.recommended_sql FROM sage.findings f
			JOIN sage.recommendation r ON r.finding_id = f.id
			WHERE f.category = $1 AND f.object_identifier = $2 AND f.status = 'open'`,
			category, index).Scan(&fx.findingID, &fx.sql)
		if err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("no %s finding for %s", category, index)
}

// queueCard runs one executor cycle and returns the hash of the card it
// queued for the finding.
func (fx *cardFixture) queueCard(t *testing.T) string {
	t.Helper()
	fx.exec.RunCycle(t.Context(), false)
	if err := fx.pool.QueryRow(t.Context(), `SELECT id FROM sage.action_queue
		WHERE finding_id = $1 AND status = 'pending'`, fx.findingID).Scan(&fx.queueID); err != nil {
		t.Fatalf("the cycle queued nothing for finding %d: %v", fx.findingID, err)
	}
	return fx.cardHash(t)
}

func (fx *cardFixture) approve(t *testing.T, hash string) (int, map[string]any) {
	t.Helper()
	return cardCall(t, fx.router(t, operatorUser()), http.MethodPost,
		fmt.Sprintf("/api/v1/approvals/%d/approve?database=orders&wait=25", fx.queueID),
		map[string]any{"card_hash": hash})
}

// definition is an index's definition, "" when there is none.
func (fx *cardFixture) definition(t *testing.T, index string) string {
	t.Helper()
	var def string
	if err := fx.pool.QueryRow(t.Context(), `SELECT COALESCE(
		pg_get_indexdef(to_regclass($1)), '')`, index).Scan(&def); err != nil {
		t.Fatal(err)
	}
	return def
}

// CHG-05 accept 1: rule, cycle, card, yes; the index is gone and the
// stored undo builds the same index back.
func TestIndexDropApproval_EveryDropRuleRunsAndCanBeUndone(t *testing.T) {
	cases := []struct{ name, indexes, category, drop, keep string }{
		{"equal", "CREATE INDEX st_a ON public.orders (status);" +
			"CREATE INDEX st_b ON public.orders (status)",
			"duplicate_index", "public.st_b", "public.st_a"},
		{"prefix", "CREATE INDEX cust ON public.orders (customer_id);" +
			"CREATE INDEX cust_status ON public.orders (customer_id, status)",
			"duplicate_index", "public.cust", "public.cust_status"},
		{"invalid", "CREATE INDEX broken ON public.orders (total);" +
			"SET allow_system_table_mods = on; UPDATE pg_index SET indisvalid = false" +
			" WHERE indexrelid = 'public.broken'::regclass; RESET allow_system_table_mods",
			"invalid_index", "public.broken", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newDropFixture(t, c.indexes)
			before := fx.definition(t, c.drop)
			fx.runRules(t, c.category, c.drop)
			code, body := fx.approve(t, fx.queueCard(t))
			if code != http.StatusOK || body["ok"] != true || body["executed"] != true {
				t.Fatalf("approve = HTTP %d %v", code, body)
			}
			if def := fx.definition(t, c.drop); def != "" {
				t.Fatalf("%s is still there: %s", c.drop, def)
			}
			if c.keep != "" && fx.definition(t, c.keep) == "" {
				t.Fatalf("%s, the copy to keep, is gone", c.keep)
			}
			id, _ := body["action_log_id"].(float64)
			if err := fx.exec.RollbackAction(t.Context(), int64(id), "undo"); err != nil {
				t.Fatalf("undo: %v", err)
			}
			if after := fx.definition(t, c.drop); before == "" || after != before {
				t.Fatalf("undo built %q, want %q", after, before)
			}
		})
	}
}

// The unused rule's rollback has the same raw form as the others. Its yes
// is accepted; the drop itself is then refused by the usage evidence, which
// this young server cannot give.
func TestIndexDropApproval_UnusedIndexPassesTheRevisionCheck(t *testing.T) {
	fx := newDropFixture(t, "CREATE INDEX total_idx ON public.orders (total)")
	f := analyzer.Finding{Category: "unused_index", Severity: "warning", ObjectType: "index",
		ObjectIdentifier: "public.total_idx", Title: "Unused index public.total_idx",
		Detail: fx.observedIndex(t, "public.total_idx"), Recommendation: "Drop it.",
		ActionRisk:     "safe",
		RecommendedSQL: analyzer.DropIndexSQL("public", "total_idx"),
		RollbackSQL:    fx.definition(t, "public.total_idx") + ";"}
	if err := analyzer.UpsertFindings(t.Context(), fx.pool, []analyzer.Finding{f}); err != nil {
		t.Fatal(err)
	}
	fx.proposeQueued(t, f)
	code, body := fx.approve(t, fx.cardHash(t))
	reason, _ := body["error"].(string)
	if code != http.StatusOK || body["ok"] != false ||
		!strings.Contains(reason, "statistics reset") {
		t.Fatalf("approve = HTTP %d %v, want it accepted and refused on evidence", code, body)
	}
	if fx.definition(t, "public.total_idx") == "" {
		t.Fatal("the index was dropped without evidence")
	}
}

// observedIndex is the identity the unused rule records with its evidence.
func (fx *cardFixture) observedIndex(t *testing.T, index string) map[string]any {
	t.Helper()
	var database, table, oid int64
	if err := fx.pool.QueryRow(t.Context(), `SELECT d.oid::bigint, i.indrelid::bigint,
		i.indexrelid::bigint FROM pg_index i, pg_database d
		WHERE i.indexrelid = $1::regclass AND d.datname = current_database()`, index).
		Scan(&database, &table, &oid); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"database_oid": database, "table_oid": table, "drop_index_oid": oid}
}

// proposeQueued stores f's recommendation as the analyzer does and queues
// it with the restore form the executor queues.
func (fx *cardFixture) proposeQueued(t *testing.T, f analyzer.Finding) {
	t.Helper()
	res, err := recommendation.NewStore(fx.pool).Propose(t.Context(),
		analyzer.RecommendationProposal("", f))
	if err != nil || res.Recommendation.FindingID == nil {
		t.Fatalf("propose: %+v %v", res, err)
	}
	rec := res.Recommendation
	fx.findingID, fx.sql = int(*rec.FindingID), f.RecommendedSQL
	undo := strings.Replace(strings.TrimSuffix(f.RollbackSQL, ";"), "CREATE INDEX ",
		"CREATE INDEX CONCURRENTLY ", 1)
	fx.queueID, err = store.NewActionStore(fx.pool).ProposeWithMetadata(t.Context(), nil,
		fx.findingID, fx.sql, undo, "safe", store.ActionProposalMetadata{
			ActionType: "drop_unused_index", PolicyDecision: "queue_approval",
			RecommendationID: rec.ID, RecommendationRevision: rec.Revision,
			ContentHash: rec.ContentHash})
	if err != nil {
		t.Fatal(err)
	}
}

// CHG-05 accept 2: the canonical comparison accepts one spelling more, not
// another change. A stale card says content_changed; a card that already
// shows the altered row is refused by the revision check.
func TestIndexDropApproval_AnotherChangeIsStillRefused(t *testing.T) {
	changes := map[string]string{
		"forward": `UPDATE sage.action_queue SET proposed_sql = replace(proposed_sql,
			';', ' ') WHERE id = $1`,
		"inverse": `UPDATE sage.action_queue SET rollback_sql = replace(rollback_sql,
			'st_b', 'st_c') WHERE id = $1`,
		"inverse columns": `UPDATE sage.action_queue SET rollback_sql = replace(rollback_sql,
			'(status)', '(total)') WHERE id = $1`,
		"revision": `UPDATE sage.recommendation SET revision = revision + 1,
			content_hash = repeat('b', 64) WHERE id = (SELECT recommendation_id
			FROM sage.action_queue WHERE id = $1)`,
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
				"CREATE INDEX st_b ON public.orders (status)")
			fx.runRules(t, "duplicate_index", "public.st_b")
			stale := fx.queueCard(t)
			if _, err := fx.pool.Exec(t.Context(), change, fx.queueID); err != nil {
				t.Fatal(err)
			}
			code, body := fx.approve(t, stale)
			want := "content_changed"
			if fresh := fx.cardHash(t); fresh == stale {
				want = "not_pending"
			} else if code == http.StatusConflict && body["code"] == want {
				code, body = fx.approve(t, fresh)
				want = "not_pending"
			}
			if code != http.StatusConflict || body["code"] != want {
				t.Fatalf("approve = HTTP %d %v, want 409 %s", code, body, want)
			}
			if fx.definition(t, "public.st_a") == "" || fx.definition(t, "public.st_b") == "" {
				t.Fatal("a refused approval dropped an index")
			}
		})
	}
}
