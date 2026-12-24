package coordinator

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each mode uses a fresh database. A competing settlement is covered by the
// fence assertions in TestReviewStageSettlementAndRedaction.
func TestFailureReceiptsAcrossQueryModes(t *testing.T) {
	for _, mode := range []pgx.QueryExecMode{
		pgx.QueryExecModeCacheStatement, pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			c, id := fixture(t)
			ctx := t.Context()
			ep, err := c.claim(ctx, id)
			if err != nil || ep == nil {
				t.Fatalf("claim review %d: %v", id, err)
			}
			cfg := c.Pool.Config()
			cfg.ConnConfig.DefaultQueryExecMode = mode
			pool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			ep.Pool = pool
			ep.Phase = "evidence pack"
			cause := &pgconn.PgError{Code: "42501", Message: "private query"}
			fail := ep.fail(ctx, cause)
			v, err := ByID(ctx, c.Pool, c.Database, id)
			if !errors.Is(fail, cause) || err != nil || v == nil || v.State != "failed" {
				t.Fatalf("failed to persist terminal review %d: %v, %v", id, fail, err)
			}
			doc, err := json.Marshal(v)
			if err != nil || strings.Contains(string(doc), "private query") {
				t.Fatal("unsanitized or invalid view", err)
			}
			for _, name := range []string{"pack", "failure"} {
				assertStageFields(t, v, name, map[string]any{
					"error_class": "permission_denied", "retryable": false, "phase": ep.Phase,
				})
			}
			assertStageFields(t, v, "model", map[string]any{"skip_code": "upstream_failure"})
		})
	}
}

func TestInvalidFailureCannotPartiallySettle(t *testing.T) {
	ctx := t.Context()
	c, id := fixture(t)
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim review %d: %v", id, err)
	}
	ep.Phase = "evidence pack"
	bad := stageStop{code: "upstream_failure", failure: &stageFailure{Details: make(chan int)}}
	var unsupported *json.UnsupportedTypeError
	if err := ep.settle(ctx, "failed", "unavailable", bad); !errors.As(err, &unsupported) {
		t.Fatalf("missing encoding error: %v", err)
	}
	// The same owner can still settle with a skip and no failure payload.
	if err := ep.settle(ctx, "failed", "unavailable", stageStop{code: "budget"}); err != nil {
		t.Fatal(err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != "failed" {
		t.Fatalf("failed to settle without a failure payload: %v", err)
	}
	assertStageFields(t, v, "pack", map[string]any{"skip_code": "budget"})
	for _, s := range v.Stages {
		if s.Name == "failure" || s.State == "failed" {
			t.Fatalf("unexpected partial receipt: %s", s.Name)
		}
	}
}
