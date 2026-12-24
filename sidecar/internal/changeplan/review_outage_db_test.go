package changeplan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func closedPool(t *testing.T, base *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), base.Config())
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	return pool
}

func reviewUser(t *testing.T, pool *pgxpool.Pool, email, role string) reviewCredential {
	t.Helper()
	var id int
	var created time.Time
	err := pool.QueryRow(context.Background(), `INSERT INTO sage.users(email,password,role)
  VALUES ($1,'x',$2) RETURNING id,created_at`, email, role).Scan(&id, &created)
	if err != nil {
		t.Fatal(err)
	}
	return reviewCredential{Kind: "user", Owner: id, CreatedUS: created.UnixMicro()}
}

// An unreachable control database is not a revocation: the cause stays
// visible and the error is retryable. A disabled or demoted approver is a
// definite refusal that says why.
func TestReviewAuthorityErrorKeepsCause(t *testing.T) {
	pool := planPool(t, "review_authority_cause")
	ctx := context.Background()
	operator := reviewUser(t, pool, "op@example.test", "operator")
	viewer := reviewUser(t, pool, "viewer@example.test", "viewer")
	a := ReviewAuthority{Control: pool}
	if err := a.check(ctx, pool, operator, "orders"); err != nil {
		t.Fatalf("live operator refused: %v", err)
	}
	down := ReviewAuthority{Control: closedPool(t, pool)}
	err := down.check(ctx, down.Control, operator, "orders")
	if !errors.Is(err, errReviewUnavailable) || errors.Is(err, errReviewAuthority) ||
		!strings.Contains(err.Error(), "closed pool") {
		t.Fatalf("outage is not a retryable error with its cause: %v", err)
	}
	err = a.check(ctx, pool, viewer, "orders")
	if !errors.Is(err, errReviewAuthority) || errors.Is(err, errReviewUnavailable) ||
		!strings.Contains(err.Error(), "operator role") {
		t.Fatalf("demoted approver: %v", err)
	}
	if _, err = pool.Exec(ctx, `UPDATE sage.users SET disabled_at=now() WHERE id=$1`,
		operator.Owner); err != nil {
		t.Fatal(err)
	}
	err = a.check(ctx, pool, operator, "orders")
	if !errors.Is(err, errReviewAuthority) || errors.Is(err, errReviewUnavailable) ||
		!strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled approver: %v", err)
	}
}

// The measurement recheck can run on a separate history store.
func TestReviewHoursOutageIsRetryable(t *testing.T) {
	pool := planPool(t, "review_hours_outage")
	to := time.Now().UTC().Truncate(time.Hour)
	r := &reviewReceipt{Measurement: reviewMeasurement{Source: "sage.query_rollup_hourly",
		Query: "101", Calls: 20, PriorCalls: 20, PriorPairs: 1, RecentPairs: 1, Ratio: 2.5,
		From: to.Add(-2 * time.Hour), To: to}}
	err := r.checkHours(context.Background(), histstore.Resolve(closedPool(t, pool)))
	if !errors.Is(err, errReviewUnavailable) || !strings.Contains(err.Error(), "closed pool") {
		t.Fatalf("history outage: %v", err)
	}
	err = r.checkHours(context.Background(), histstore.Resolve(pool))
	if err == nil || errors.Is(err, errReviewUnavailable) {
		t.Fatalf("missing hours must refuse, not retry: %v", err)
	}
}

// A retryable failure keeps the approved plan; a refusal voids it and keeps
// the reason on the event.
func TestReviewStartVoidsOnlyOnRefusal(t *testing.T) {
	f := newEngineFixture(t, "review_void_refusal")
	p := f.approved(chain(1, 101))
	outage := errors.Join(errReviewUnavailable, errors.New("dial tcp: connection refused"))
	err := f.engine.inTx(f.ctx, func(tx pgx.Tx) error {
		return f.engine.voidReview(f.ctx, tx, p, outage)
	})
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("outage swallowed: %v", err)
	}
	if got := f.get(p.ID); got.Status != StatusApproved || liveApprovals(t, f.store, p.ID) != 1 {
		t.Fatalf("outage voided the plan: %s", got.Status)
	}
	refusal := errors.New("the approver no longer holds the operator role on db1")
	err = f.engine.inTx(f.ctx, func(tx pgx.Tx) error {
		return f.engine.voidReview(f.ctx, tx, p, refusal)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.get(p.ID); got.Status != StatusVoided {
		t.Fatalf("refusal kept the plan: %s", got.Status)
	}
	for _, ev := range f.events(p.ID) {
		if ev.Kind == EventVoided && ev.Detail["detail"] == refusal.Error() {
			return
		}
	}
	t.Fatal("the void lost its reason")
}

// Each refusal before the binding read names its own cause.
func TestReviewProofNamesEachRefusal(t *testing.T) {
	p := chain(1, 101)
	p.OriginRef = reviewPrefix + "1"
	p.PlanHash = PlanHash(p)
	two := chain(2, 101)
	two.OriginRef, two.PlanHash = p.OriginRef, PlanHash(two)
	operator := chain(1, 101)
	operator.PlanHash = PlanHash(operator)
	edited := p
	edited.Goal += " (edited)"
	for _, tc := range []struct {
		name  string
		pilot bool
		plan  Plan
		want  string
	}{
		{"disabled", false, p, "review pilot is disabled"},
		{"two steps", true, two, "a review plan has exactly one step"},
		{"not a review", true, operator, "the plan is not a review proposal"},
		{"edited", true, edited, "the plan no longer matches its hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore(nil).WithReviewPilot(tc.pilot)
			_, err := s.reviewProof(context.Background(), nil, tc.plan, "", false)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("refusal %v, want %q", err, tc.want)
			}
		})
	}
}
