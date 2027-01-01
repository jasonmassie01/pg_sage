package upgradecheck

import (
	"strings"
	"testing"
)

// Exercise the real reader, including zero totals. Only the previous major
// on PG19 is supplied. PG14 is the libc control for the same two methods.
func TestPG19PartitionHandoffPrior(t *testing.T) {
	d := boundsTextSource(t)
	checkPriorTextBrief(t, d, false)
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		"CREATE TABLE public.routed (w text) PARTITION BY LIST (soundex(w))",
		"CREATE VIEW public.scores AS SELECT difference(body,'Anne') AS score FROM public.docs",
		"CREATE MATERIALIZED VIEW public.by_score AS SELECT score FROM public.scores",
		"CREATE MATERIALIZED VIEW public.direct_code AS SELECT soundex(body) FROM public.docs")
	checkPriorTextBrief(t, d, true)
}

func checkPriorTextBrief(t *testing.T, d liveDB, populated bool) {
	t.Helper()
	tx, in := proofInput(t, d)
	for _, method := range []string{Logical, BlueGreen} {
		in.target.Method = method
		c, err := runOne(d.ctx, tx, check{"U5", "Text", checkCollations}, in)
		if err != nil || c.SQLState != "" {
			t.Fatalf("PG%d %s catalog: %+v %v", d.major, method, c, err)
		}
		b := newBrief(truthReport(c, method), briefFacts{}, BriefOptions{})
		step := stepIndex(t, b, "reindex_plan")
		if d.major >= 15 {
			requireTextCaveat(t, c.Reason)
			for _, kind := range []string{"index", "stored", "review"} {
				if _, present := c.Totals[kind]; !present {
					t.Errorf("missing %s counts on ICU for %s", kind, method)
				}
			}
			if populated {
				if c.Status != Warn || c.Total != 1 || !c.Incomplete ||
					len(c.Rows) != 1 || c.Rows[0]["name"] != "public.direct_code" ||
					step.Owner != "operator" || !strings.Contains(step.Detail, "public.direct_code") {
					t.Errorf("%s must retain only its direct review: %+v %+v", method, c, step)
				}
				requireTextCaveat(t, b.CollationReindex.Reason)
				continue
			}
		}
		// A clean result and the original no-count control serialize identically.
		old := c
		old.Totals = nil
		prior := newBrief(truthReport(old, method), briefFacts{}, BriefOptions{})
		if c.Status != Pass || c.Total != 0 || c.Incomplete || step.Owner != "pg_sage" ||
			step.Detail != "No index rebuilds identified" || prior.Hash != b.Hash {
			t.Errorf("PG%d %s changed clean brief: %+v %+v", d.major, method, c, step)
		}
	}
}

// Read both persisted surfaces after replay. Concurrent delivery is covered by
// TestPostUpgradeDB_TwoChangeEventsAndEightProducersMakeOnePlan.
func storedPartitionAdvice(t *testing.T, d liveDB) (string, string) {
	t.Helper()
	var short string
	var work []string
	err := d.pool.QueryRow(d.ctx, `SELECT recommendation, detail->'work'
        FROM sage.findings f WHERE category='post_upgrade_review' AND status='open'
          AND occurrence_count=1 AND detail->>'operator_only'='true' AND recommended_sql=''
          AND NOT EXISTS (SELECT FROM sage.plan_step WHERE finding_id=f.id)`).Scan(&short, &work)
	if err != nil || len(work) == 0 || !strings.Contains(short, "--no-statistics") {
		t.Fatalf("incomplete manual recommendation %q, work %v, err %v", short, work, err)
	}
	return short, strings.Join(work, " ")
}

func requireViewOrder(t *testing.T, message string) {
	t.Helper()
	for _, word := range []string{"defining query", "upstream", "first", "fresh"} {
		if !strings.Contains(strings.ToLower(message), word) {
			t.Errorf("missing %q for dependent materialized views: %q", word, message)
		}
	}
}

func TestPG19PartitionHandoffOrder(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, routedWords,
		"CREATE MATERIALIZED VIEW public.z_parent AS SELECT * FROM public.unused",
		"CREATE MATERIALIZED VIEW public.a_child AS SELECT * FROM public.z_parent")
	c, b := truthTextBrief(t, d)
	if c.Total != 3 || !b.CollationReindex.InventoryComplete {
		t.Fatalf("expected key and both caches: %+v", c)
	}
	for _, item := range b.CollationReindex.Review {
		if item.Kind == "materialized view" {
			requireViewOrder(t, item.Reason)
		}
	}
	requireViewOrder(t, stepIndex(t, b, "reindex_plan").Detail)
	verifySavedTextHandoff(t, d, b, "public.z_parent", "public.a_child", "public.routed")
	short, work := storedPartitionAdvice(t, d)
	for _, msg := range []string{short, work} {
		requireCurrentRouting(t, msg)
		requireViewOrder(t, msg)
		requireTextCaveat(t, msg)
		if !strings.Contains(msg, "public.routed") ||
			!(strings.Contains(msg, "public.a_child") || strings.Contains(msg, "public.z_parent")) {
			t.Errorf("expected examples for both comparisons: %q", msg)
		}
		if d.major < 19 && !strings.Contains(msg, "This server runs PostgreSQL") {
			t.Errorf("lost the version mismatch: %q", msg)
		}
	}
}

// Supply a move without a saved brief. Keep the live server's actual
// catalog version, including the missing database collation field on 14.
func TestPG19PartitionHandoffLive(t *testing.T) {
	d := currentMajorStore(t)
	d.exec(t, "CREATE SCHEMA codes", "CREATE EXTENSION fuzzystrmatch WITH SCHEMA codes", routedWords)
	tx, in := proofInput(t, d)
	in.src.major = 19
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid event fixture")
	}
	re, err := destinationText(d.ctx, tx, in.src, event)
	if err != nil || re == nil || re.ReviewTotal != 1 || len(re.Review) != 1 ||
		re.Review[0].Name != "public.routed" {
		t.Fatalf("expected one live key: %+v %v", re, err)
	}
	args := postUpgradeInput{Database: d.name, Change: event, LiveText: re}
	draft := buildPostUpgrade(args)
	if len(draft.Plan.Steps) != 0 {
		t.Fatalf("unexpected maintenance proposal: %+v", draft.Plan.Steps)
	}
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for range 2 {
		if err := recordUpgradeReview(d.ctx, conn, args, draft); err != nil {
			t.Fatalf("persist live review: %v", err)
		}
	}
	short, work := storedPartitionAdvice(t, d)
	for _, msg := range []string{short, work} {
		requireCurrentRouting(t, msg)
		requireTextCaveat(t, msg)
		if !strings.Contains(msg, "public.routed") || !strings.Contains(msg, "incomplete") {
			t.Errorf("lost live key or missing-brief warning: %q", msg)
		}
	}
}
