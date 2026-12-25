package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/parsetree"
)

type missingContinuation struct{}

func (missingContinuation) Record(context.Context, Record) error {
	return errors.New("continuation unavailable")
}

// The executor tests race retries and exercise transactional and top-level failures.
func TestExpansionCannotAcknowledgeAMissingContinuation(t *testing.T) {
	parsetree.Require(t)
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "migration_receipt"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, "CREATE TABLE public.users(email text)"); err != nil {
		t.Fatal(err)
	}
	f := newFixture()
	f.gate.decision.EvidenceID = "ev_mig_before"
	o := NewOrchestrator(f.planner, f.rehearser, f.gate,
		NewPostgresApplier(pool, time.Second, 10*time.Second), missingContinuation{})
	result, err := o.Apply(ctx, request())
	if !errors.Is(err, executor.ErrExecutedButUnrecorded) || result.Verdict != VerdictParked ||
		result.EvidenceID != f.gate.decision.EvidenceID {
		t.Fatalf("false continuation success: %+v %v", result, err)
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT a.id>0 AND x.state='recorded' AND x.operation=a.sql_executed
 AND x.pre_state->>'evidence_id'=$1 AND x.pre_state->>'source_hash'=$2
 AND EXISTS (SELECT FROM pg_index WHERE indrelid='public.users'::regclass AND indisvalid)
 FROM sage.execution_attempt x JOIN sage.action_log a ON a.id=x.action_id
 WHERE x.effect_kind='migration'`, result.EvidenceID, migrationHash(request().SQL)).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("missing migration step ledger: %t %v", ok, err)
	}
}
