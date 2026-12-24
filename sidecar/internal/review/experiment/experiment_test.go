package experiment

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m.Run, "internal/review/experiment")) }

func request() Request {
	return Request{Database: "orders", Schema: "public", Table: "events", Column: "status",
		Target: 100, Probe: IntegerZero, EvidenceID: strings.Repeat("a", 64)}
}

func cliff(t *testing.T) candidate.Candidate {
	t.Helper()
	c := candidate.Candidate{Generator: "planstability", Kind: "skew_cliff",
		Target: "public.events.status", ActionType: executor.ActionTypeSetColumnStatistics,
		EvidenceIDs: []string{"query:8"}}
	var err error
	c.ForwardSQL, err = executor.SetColumnStatisticsSQL("public", "events", "status", 100)
	if err != nil {
		t.Fatal(err)
	}
	c.RollbackSQL, err = executor.SetColumnStatisticsSQL("public", "events", "status", 1)
	if err != nil {
		t.Fatal(err)
	}
	c.ID = candidate.NewID(c.Generator, c.Kind, c.Target, c.ForwardSQL)
	return c
}

func assertAdvisory(t *testing.T, r Result, why string) {
	t.Helper()
	if r.Status != "advisory" || r.Proposal != nil || !strings.Contains(r.Reason, why) {
		t.Fatalf("want advisory %q, got %+v", why, r)
	}
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "do_not_log") ||
		strings.Contains(string(raw), "postgres://") {
		t.Fatal("result cannot be safely encoded")
	}
}

// Inputs share no mutable state. Simultaneous runs are tested on real databases.
func TestExperimentRejectsUnsupportedRequestsBeforeProvisioning(t *testing.T) {
	run := &Runner{Database: "orders", Approved: true, MaxAge: time.Hour, Timeout: time.Minute}
	for _, mutate := range []func(*Request){
		func(q *Request) { q.Database = "billing" }, func(q *Request) { q.Schema = "sage" },
		func(q *Request) { q.Table = "x; select 1" }, func(q *Request) { q.Column = "" },
		func(q *Request) { q.Schema = "pg_catalog" }, func(q *Request) { q.Probe = "custom" },
		func(q *Request) { q.Target = 0 }, func(q *Request) { q.Target = 1001 },
		func(q *Request) { q.EvidenceID = "do_not_log" },
	} {
		q := request()
		mutate(&q)
		assertAdvisory(t, run.Run(t.Context(), q), "request")
	}
	var absent *Runner
	assertAdvisory(t, absent.Run(t.Context(), request()), "approved")
	run.Approved = false
	assertAdvisory(t, run.Run(t.Context(), request()), "approved")
	run.Approved = true
	run.Timeout = 0
	assertAdvisory(t, run.Run(t.Context(), request()), "budget")
	run.Timeout = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assertAdvisory(t, run.Run(ctx, request()), "cancel")
}

func TestCandidateRefusesMismatchedEvidenceOrStatements(t *testing.T) {
	run := &Runner{Database: "orders", Approved: true, MaxAge: time.Hour, Timeout: time.Minute}
	for _, mutate := range []func(*candidate.Candidate){
		func(c *candidate.Candidate) { c.Target = "other.events.status" },
		func(c *candidate.Candidate) { c.EvidenceIDs = nil },
		func(c *candidate.Candidate) { c.Kind = "time_ordered_cliff" },
		func(c *candidate.Candidate) { c.Generator = "other" },
		func(c *candidate.Candidate) { c.ActionType = "analyze_table" },
		func(c *candidate.Candidate) { c.ID = "" },
		func(c *candidate.Candidate) { c.ForwardSQL += "; SELECT 1" },
		func(c *candidate.Candidate) { c.RollbackSQL = "" },
	} {
		c := cliff(t)
		mutate(&c)
		assertAdvisory(t, run.Candidate(t.Context(), c), "candidate")
	}
}
