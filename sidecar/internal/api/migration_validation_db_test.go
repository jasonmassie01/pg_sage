//go:build cgo && integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const validTotal = "ALTER TABLE public.invoice VALIDATE CONSTRAINT total_due"
const verifiedTotal = "PostgreSQL verified NOT NULL on the approved column."

type validationSite struct {
	mgr           *fleet.DatabaseManager
	pool          *pgxpool.Pool
	lint, request http.Handler
	major         int
}

func newValidationSite(t *testing.T) validationSite {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "proofoffer"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := validationSite{pool: pool, mgr: fleet.NewManager(&config.Config{Mode: "fleet"})}
	version := "SELECT current_setting('server_version_num')::int / 10000"
	if err := pool.QueryRow(ctx, version).Scan(&s.major); err != nil {
		t.Fatal(err)
	}
	s.exec(t, `CREATE TABLE public.invoice(id int, due int DEFAULT 17);
		INSERT INTO public.invoice VALUES (1,4),(2,3);
		ALTER TABLE public.invoice ADD CONSTRAINT comparison CHECK (id <= due) NOT VALID`)
	if s.major >= 18 {
		s.exec(t, "ALTER TABLE public.invoice ADD CONSTRAINT total_due NOT NULL due NOT VALID")
	}
	// Same catalog on both registrations, including all system and object IDs.
	for _, name := range []string{"ledger", "rehearsal"} {
		s.register(t, name)
	}
	s.lint = migrationLintHandler(newMigrationLintDeps(s.mgr, nil))
	s.request = validationHandler(liveValidation(s.mgr))
	return s
}

func (s validationSite) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (s validationSite) register(t *testing.T, name string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.CloudEnvironment = "postgres"
	cfg.Trust.Level = "advisory"
	e := executor.New(s.pool, cfg, time.Time{}, func(string, string, ...any) {})
	e.WithDatabaseName(name)
	e.WithActionStore(store.NewActionStore(s.pool), "approval")
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	e.EnableStandingPolicyDocument(doc, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := e.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	s.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, Pool: s.pool,
		Config: config.DatabaseConfig{Name: name}, Status: &fleet.InstanceStatus{}, Executor: e})
}

func (s validationSite) review(t *testing.T, db, sql string) string {
	t.Helper()
	body := lintBody(t, map[string]string{"sql": sql, "database": db})
	r := postLint(t, s.lint, testViewerUser(), body)
	var report migration.Report
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &report) != nil || len(report.Statements) != 1 {
		t.Fatalf("lint failed %d, sentences=%d", r.Code, len(report.Statements))
	}
	row := report.Statements[0]
	v := row.Validation
	if v == nil || report.Verdict == migration.VerdictSafe {
		t.Fatal("lost validation warning")
	}
	if s.major < 18 || sql != validTotal {
		if v.State != "unsupported" || v.Proof != "" || v.Column != "" {
			t.Errorf("unsupported target has a column or an offer, state=%s column=%s", v.State, v.Column)
		}
	} else if len(v.Proof) != 64 || v.State != "pending" || v.Column != "due" ||
		strings.Contains(row.Note, "must supply") {
		t.Errorf("a default can supply this column, state=%s note=%s", v.State, row.Note)
	}
	return v.Proof
}

func (s validationSite) propose(t *testing.T, proof string, status int) int {
	t.Helper()
	body := lintBody(t, map[string]string{"sql": validTotal, "database": "ledger", "proof": proof})
	r := postLint(t, s.request, &auth.User{ID: 7}, body)
	var rec struct {
		QueueID int `json:"queue_id"`
	}
	if json.Unmarshal(r.Body.Bytes(), &rec) != nil || r.Code != status ||
		(rec.QueueID > 0) != (status == 201) {
		t.Errorf("expected %d, got %d, queue %d", status, r.Code, rec.QueueID)
	}
	return rec.QueueID
}

func TestValidationRequestExactRegistration(t *testing.T) {
	s := newValidationSite(t)
	s.review(t, "ledger", "ALTER TABLE public.invoice VALIDATE CONSTRAINT comparison")
	proof := s.review(t, "ledger", validTotal)
	if s.major < 18 {
		return
	}
	copyProof := s.review(t, "rehearsal", validTotal)
	if copyProof == proof {
		t.Error("review survived a database change")
	}
	s.propose(t, copyProof, 409)
	s.mgr.RegisterInstance(s.mgr.GetInstance("ledger"))
	again := s.review(t, "ledger", validTotal)
	if again == proof {
		t.Error("review survived republication")
	}
	s.propose(t, proof, 409)
	var count int
	stmt := "SELECT count(*) FROM sage.action_queue"
	if err := s.pool.QueryRow(context.Background(), stmt).Scan(&count); err != nil || count != 0 {
		t.Errorf("unexpected queue size %d err=%v", count, err)
	}
	s.propose(t, again, 201)
}

func TestValidationRequestRecordedResult(t *testing.T) {
	s := newValidationSite(t)
	proof := s.review(t, "ledger", validTotal)
	if s.major < 18 {
		return
	}
	id := s.propose(t, proof, 201)
	as := store.NewActionStore(s.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := as.GetByID(ctx, id)
	if err != nil || a.Status != "pending" {
		t.Fatalf("proposal %d, err=%v", id, err)
	}
	ctx = store.WithExpectedProposal(ctx, a.ProposalRef())
	ctx = context.WithValue(ctx, approvalWaitKey{}, 3*time.Second)
	e := s.mgr.GetInstance("ledger").Executor
	body, refusal := approveAndRunExpecting(ctx, as, e, id, 8, a.ProposedSQL)
	if refusal != nil || body["execution_started"] != true || body["queue_id"] != id {
		t.Errorf("browser missing async receipt, started=%v id=%v", body["execution_started"], id)
	}
	c := completedValidation(t, ctx, as, id)
	progress := changeProgressBody(id, c)
	if progress["label"] != verifiedTotal || progress["result_text"] != verifiedTotal ||
		progress["result_state"] != "not_measurable" || c.Verification != "verified" {
		t.Errorf("verified receipt lost, got %v %v", progress["label"], progress["result_state"])
	}
	s.exec(t, `UPDATE sage.action_queue SET precondition_hash=repeat('0',64) WHERE id=$1`, id)
	changed, err := as.Change(ctx, id)
	if err != nil || changeProgressBody(id, changed)["label"] == verifiedTotal {
		t.Errorf("attributed success to a different approval, read=%v", err)
	}
}

func completedValidation(t *testing.T, ctx context.Context,
	as *store.ActionStore, id int) store.ChangeProgress {
	t.Helper()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		c, err := as.Change(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != "approved" {
			if c.Status != "executed" || c.ActionID == nil || c.Outcome != "success" {
				t.Fatalf("status=%q outcome=%q code=%q", c.Status, c.Outcome, c.Code)
			}
			return c
		}
		select {
		case <-ctx.Done():
			t.Fatal("never received terminal validation")
		case <-tick.C:
		}
	}
}

func TestValidationRequestScheduledOnAnotherRegistration(t *testing.T) {
	s := newValidationSite(t)
	proof := s.review(t, "ledger", validTotal)
	if s.major < 18 {
		return
	}
	id := s.propose(t, proof, 201)
	as := store.NewActionStore(s.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := as.GetByID(ctx, id)
	if err != nil || a.Status != "pending" {
		t.Fatalf("proposal %d err=%v", id, err)
	}
	ctx = store.WithExpectedProposal(ctx, a.ProposalRef())
	expires := a.ExpiresAt.Add(time.Hour)
	q, err := as.Schedule(ctx, id, 8, a.ProposedSQL, time.Now().Add(-time.Minute), &expires)
	if err != nil || q.Status != "scheduled" {
		t.Fatalf("schedule %d err=%v", id, err)
	}
	n := s.mgr.GetInstance("rehearsal").Executor.RunScheduledApprovals(ctx)
	var untouched bool
	err = s.pool.QueryRow(ctx, `SELECT NOT c.convalidated
		AND NOT EXISTS (SELECT FROM sage.execution_attempt WHERE finding_id=$1)
		AND NOT EXISTS (SELECT FROM sage.action_log WHERE finding_id=$1)
		FROM pg_constraint c WHERE c.conrelid='public.invoice'::regclass
		AND c.conname='total_due'`, a.FindingID).Scan(&untouched)
	if err != nil || !untouched || n != 0 {
		t.Fatalf("another registration claimed the job, ran=%d intact=%v err=%v", n, untouched, err)
	}
}

func TestValidationRequestNullReceipt(t *testing.T) {
	s := newValidationSite(t)
	if s.major < 18 {
		s.review(t, "ledger", validTotal)
		return
	}
	s.exec(t, `ALTER TABLE public.invoice DROP CONSTRAINT total_due;
		INSERT INTO public.invoice VALUES(3, NULL);
		ALTER TABLE public.invoice ADD CONSTRAINT total_due NOT NULL due NOT VALID`)
	id := s.propose(t, s.review(t, "ledger", validTotal), 201)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	as := store.NewActionStore(s.pool)
	e := s.mgr.GetInstance("ledger").Executor
	body, refusal := approveAndRun(ctx, as, e, id, 8)
	if refusal != nil || body["status"] != "failed" || body["executed"] != false {
		t.Errorf("lost rejection for %d status=%v", id, body["status"])
	}
	c, err := as.Change(ctx, id)
	b := changeProgressBody(id, c)
	if err != nil || c.Code != "validation_nulls" || c.ActionID == nil ||
		b["label"] != "NOT NULL validation failed" || b["result_text"] != c.Detail ||
		!strings.Contains(c.Detail, "owner") || b["run_state"] != "failed" {
		t.Errorf("incorrect outcome, code=%q label=%v err=%v", c.Code, b["label"], err)
	}
}
