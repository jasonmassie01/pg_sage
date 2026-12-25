package agentask

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/policy"
)

func TestAskShapes(t *testing.T) {
	t.Parallel()
	good := []Ask{
		{Kind: "fix_issue", IssueID: "finding:db:index:x"},
		{Kind: "add_index", DDL: "CREATE INDEX ON orders (customer_id)"},
		{Kind: "drop_index", Object: "public.index"},
		{Kind: "keep_hands_off", Object: "public.orders", Because: "leave_alone"},
		{Kind: "read_rows", Tables: []Table{{Table: "public.orders", Columns: []string{"id"}}}, Hours: 2160},
	}
	for _, a := range good {
		if err := a.Validate(strings.Repeat("x", 500)); err != nil {
			t.Fatalf("%+v: %v", a, err)
		}
		for _, bad := range []string{"", "  ", strings.Repeat("x", 501)} {
			if !errors.Is(a.Validate(bad), ErrInvalid) {
				t.Errorf("%s accepted bad reason", a.Kind)
			}
		}
	}
	for _, a := range []Ask{{}, {Kind: "read_rows", Hours: 2161}, {Kind: "fix_issue"},
		{Kind: "keep_hands_off", Object: "*.*", Because: "leave_alone"},
		{Kind: "drop_index", Object: "x"}, {Kind: "add_index", DDL: " ", Hours: 1},
		{Kind: "read_rows", Tables: []Table{{Table: "app.orders"}}}} {
		if err := a.Validate("reason"); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %+v: %v", a, err)
		}
	}
	if _, err := Submit(context.Background(), Submission{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty submission: %v", err)
	}
}

func TestAgentNeverSelfApprovesAnIndex(t *testing.T) {
	for _, tc := range []struct {
		v      policy.Verdict
		reason policy.Reason
		want   string
	}{
		{policy.VerdictExecute, "", "ask"}, {policy.VerdictQueueApproval, "", "ask"},
		{policy.VerdictObserveOnly, policy.ReasonAgentProposalRecorded, "ask"},
		{policy.VerdictObserveOnly, policy.ReasonObserveOnly, "tell"},
		{policy.VerdictBlocked, "emergency_stop", "refuse"},
	} {
		a := Decision(policy.Decision{Verdict: tc.v, Reason: tc.reason})
		if a.Verdict != tc.want || a.Text == "" || a.Fix == "" || a.Handle != "" {
			t.Errorf("%s returned %+v", tc.v, a)
		}
	}
}
