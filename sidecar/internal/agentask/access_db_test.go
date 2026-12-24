package agentask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

type reviewGate struct{ policy.Gate }

// No writes to the queue here. Concurrent queue behavior is tested separately.
func TestPrivateReadRequestDoesNotReachReviewer(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "ask_columns"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const ddl = "CREATE TABLE public.purchases (quantity integer, email text)"
	if _, err = pool.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	var sent []Table
	submit := func(cols ...string) (Answer, error) {
		sent = nil
		s := Submission{Pool: pool, Actor: "mcp:billing", Database: "shop", Gate: reviewGate{},
			Reason: "total quantity by order", Ask: Ask{Kind: "read_rows", Hours: 1,
				Tables: []Table{{Table: "public.purchases", Columns: cols}}}}
		s.Other = func(_ context.Context, q Submission) (Answer, error) {
			sent = q.Ask.Tables
			return Answer{Verdict: "ask", Text: "Queued."}, nil
		}
		return Submit(ctx, s)
	}
	a, err := submit("quantity", "email")
	if err != nil || a.Verdict != "ask" || !strings.Contains(a.Text, "public.purchases.email") ||
		len(sent) != 1 || sent[0].Table != "public.purchases" ||
		!slices.Equal(sent[0].Columns, []string{"quantity"}) {
		t.Fatalf("mixed request: %#v, %v, sent %#v", a, err, sent)
	}
	a, err = submit("email")
	if err != nil || a.Verdict != "refuse" || a.Reason != "agent_classification" || a.Fix == "" || sent != nil {
		t.Fatalf("private request: %#v, %v, sent %#v", a, err, sent)
	}
	if _, err = submit("quantity", "stale"); !errors.Is(err, ErrInvalid) || sent != nil {
		t.Fatalf("missing column: %v, sent %#v", err, sent)
	}
}

func TestRequestServiceErrors(t *testing.T) {
	t.Parallel()
	s := Submission{Ask: Ask{Kind: "keep_hands_off"}}
	if a, err := s.other(t.Context()); err == nil || !strings.Contains(err.Error(), "unavailable") ||
		a.Verdict != "" {
		t.Fatalf("absent service: %#v, %v", a, err)
	}
	s.Other = func(context.Context, Submission) (Answer, error) {
		return Answer{}, asklimit.ErrFull
	}
	a, err := s.other(t.Context())
	if err != nil || a.Verdict != "refuse" || a.Reason != "too_many_requests" || a.Fix == "" {
		t.Fatalf("full queue: %#v, %v", a, err)
	}
	s.Other = func(ctx context.Context, _ Submission) (Answer, error) {
		return Answer{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if a, err = s.other(ctx); a.Verdict != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: %#v, %v", a, err)
	}
}
