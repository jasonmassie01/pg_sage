package main

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/firstlook"
)

// Each runtime serializes rechecks. The adjacent flight tests cover concurrent
// callers. Here the sequence matters because every read checks its predecessor.
func TestPostureLimitSummaryTransitions(t *testing.T) {
	_, pool, ctx := firstLookDB(t)
	store := firstlook.NewStore(pool)
	run := recheckRun(pool)
	chat := &countingChatter{}
	run.summarizer, run.model = firstlook.NewSummarizer(chat), "model-a"
	now := time.Now()
	cases := []struct {
		cut   bool
		text  string
		calls int
	}{
		{false, "An index duplicates another.", 1},
		{false, "An index duplicates another.", 1},
		{true, "The access check is partial.", 2},
		{true, "The access check is partial.", 2},
		{false, "The access check now completed.", 3},
	}
	for i, tc := range cases {
		chat.reply = `{"summary":"` + tc.text + `"}`
		r := firstlook.Report{Database: "app", StartedAt: now, FinishedAt: now,
			Items: []firstlook.Item{fpItem(firstlook.RuleDuplicateIndex, "i", "warning")},
			Checks: []firstlook.Check{{Rule: "AP-03", Section: firstlook.SectionAgentPosture,
				Status: firstlook.CheckOK, Truncated: tc.cut}}}
		id, err := store.Save(ctx, r)
		if err != nil || id == 0 {
			t.Fatalf("save step %d: id %d err %v", i, id, err)
		}
		r.ID = id
		got := run.summarize(ctx, r)
		saved, found, err := store.Latest(ctx, r.Database)
		if err != nil || !found || saved.ID != id || saved.Summary != tc.text ||
			got.Summary != tc.text || got.SummaryModel != run.model || chat.calls != tc.calls {
			t.Fatalf("step %d got %q, saved %q, calls %d, err %v", i,
				got.Summary, saved.Summary, chat.calls, err)
		}
	}
}

func TestPostureLimitFingerprintSeparatesLegacyAndComplete(t *testing.T) {
	fp := func(c firstlook.Check) string {
		return summaryFingerprint(firstlook.Report{Checks: []firstlook.Check{c},
			Items: []firstlook.Item{fpItem(firstlook.RuleDuplicateIndex, "i", "warning")}})
	}
	c := firstlook.Check{Rule: "AP-03", Section: firstlook.SectionAgentPosture,
		Status: firstlook.CheckOK}
	base := fp(c)
	c.Retried, c.Note = true, "first attempt: timeout"
	if fp(c) != base {
		t.Fatal("a resolved timeout alone changed the summary identity")
	}
	c.Note = "relations: first 50,000 rows read, later rows not checked; first attempt: timeout"
	old := fp(c)
	if old == base {
		t.Fatal("a prior limited report could be reused for a complete one")
	}
	c.Truncated = true
	if fp(c) == base || fp(c) == old {
		t.Fatal("the structured update could reuse a legacy headline that omitted the limit")
	}
}
