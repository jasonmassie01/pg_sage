package validation

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// Live identity, SQL error-free scans and replacement are covered by
// TestValidationReviewLive and the executor's transaction tests.
func pendingProof() Proof {
	return Proof{
		Identity: Identity{
			Target: Target{"sales", "orders", "paid"}, Major: 19, System: "123", Database: 1,
			Namespace: 2, RelationOID: 3, File: 4, ConstraintOID: 5, Column: "amount",
			Number: 1, Type: 23,
		},
		State: "pending", Bytes: 8192,
	}
}

func TestProofBinding(t *testing.T) {
	initial := pendingProof()
	id := initial.Digest()
	if len(id) != 64 || !initial.Pending() || initial.VerifiedFrom(initial) {
		t.Fatalf("initial proof %q", id)
	}
	next := initial
	next.State = "validated"
	if !next.VerifiedFrom(initial) || next.Pending() || next.Digest() != "" {
		t.Fatal("expected validated, with no new proposal")
	}
	mutations := []func(*Proof){
		func(p *Proof) { p.Major = 18 }, func(p *Proof) { p.Database++ },
		func(p *Proof) { p.Schema = "other" }, func(p *Proof) { p.Constraint = "owes" },
		func(p *Proof) { p.Table = "items" }, func(p *Proof) { p.System = "456" },
		func(p *Proof) { p.Namespace++ }, func(p *Proof) { p.RelationOID++ },
		func(p *Proof) { p.File++ }, func(p *Proof) { p.ConstraintOID++ },
		func(p *Proof) { p.Column = "cost" }, func(p *Proof) { p.Type++ }, func(p *Proof) { p.Number++ },
	}
	for i, mutate := range mutations {
		changed := initial
		mutate(&changed)
		if changed.Digest() == id || next.VerifiedFrom(changed) {
			t.Errorf("identity mutation %d did not invalidate review", i)
		}
	}
}

func TestProofLimits(t *testing.T) {
	base := pendingProof()
	for _, n := range []int64{-1, 0, 1 << 24, 1<<24 + 1} {
		p := base
		p.Bytes = n
		want := n >= 0 && n <= 1<<24
		if p.Pending() != want || (p.Digest() == base.Digest()) != want {
			t.Errorf("size %d allowed=%v", n, p.Pending())
		}
	}
	for _, state := range []string{"", "missing", "unsupported", "busy", "too_large", "PENDING"} {
		p := base
		p.State = state
		if p.Pending() || p.Digest() != "" || p.VerifiedFrom(base) {
			t.Errorf("invalid state %q is actionable", state)
		}
	}
	for _, p := range []Proof{{}, {State: "pending"}, {State: "validated"}} {
		if p.Pending() || p.Digest() != "" || p.VerifiedFrom(Proof{}) {
			t.Error("missing evidence was accepted")
		}
	}
}

type brokenCatalog struct {
	catalogread.Querier
	err error
}

func (c brokenCatalog) QueryRow(context.Context, string, ...any) pgx.Row { return c }
func (c brokenCatalog) Scan(...any) error                                { return c.err }

func TestProofReadErrors(t *testing.T) {
	ctx := context.Background()
	key := pendingProof().Target
	for _, db := range []catalogread.Querier{nil, brokenCatalog{err: context.DeadlineExceeded}} {
		p, err := Inspect(ctx, db, key)
		if err == nil || p.Pending() || p.Digest() != "" {
			t.Fatalf("unknown evidence gave %+v, %v", p, err)
		}
		if db != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lost deadline: %v", err)
		}
	}
	if p, err := Inspect(ctx, brokenCatalog{err: pgx.ErrNoRows}, Target{}); err == nil || p.Pending() {
		t.Fatalf("empty target returned %+v %v", p, err)
	}
}
