// Package agentask describes a typed request for review. SQL executes only via
// the normal approval and execution paths.
package agentask

import (
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"

	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

type Table struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
}

type Ask struct {
	Kind    string  `json:"kind"`
	IssueID string  `json:"issue_id,omitempty"`
	DDL     string  `json:"ddl,omitempty"`
	Object  string  `json:"object,omitempty"`
	Because string  `json:"because,omitempty"`
	Tables  []Table `json:"tables,omitempty"`
	Hours   int     `json:"hours,omitempty"`
}

type Answer struct {
	Verdict   string `json:"verdict"`
	State     string `json:"state,omitempty"`
	Handle    string `json:"handle,omitempty"`
	Reason    string `json:"reason"`
	Text      string `json:"text"`
	Fix       string `json:"fix"`
	Title     string `json:"title,omitempty"`
	DecideURL string `json:"decide_url,omitempty"`
}

var ErrInvalid = errors.New("invalid request")

func invalid(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }

func plain(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max &&
		strings.IndexFunc(s, unicode.IsControl) < 0 && utf8.ValidString(s)
}

func qualified(name string) bool {
	schema, object, ok := strings.Cut(name, ".")
	return ok && plain(schema, 63) && plain(object, 63) && !strings.Contains(object, ".") &&
		!strings.ContainsAny(name, "*;")
}

func (a Ask) Validate(reason string) error {
	if !plain(reason, 500) {
		return invalid("Give a reason of 1 to 500 characters.")
	}
	if a.Kind != "fix_issue" && a.IssueID != "" || a.Kind != "add_index" && a.DDL != "" ||
		a.Kind != "read_rows" && (a.Tables != nil || a.Hours != 0) ||
		a.Kind != "keep_hands_off" && a.Because != "" ||
		a.Kind != "keep_hands_off" && a.Kind != "drop_index" && a.Object != "" {
		return invalid("Use only the fields for one kind of change.")
	}
	switch a.Kind {
	case "fix_issue":
		if !plain(a.IssueID, 2048) {
			return invalid("Choose an issue from list_issues.")
		}
	case "add_index":
		if strings.TrimSpace(a.DDL) == "" || len(a.DDL) > 20000 {
			return invalid("Give one short CREATE INDEX statement.")
		}
	case "drop_index", "keep_hands_off":
		if !qualified(a.Object) {
			return invalid("Give one schema and object name.")
		}
		if a.Kind == "keep_hands_off" && a.Because != "app_owns_it" && a.Because != "leave_alone" {
			return invalid("Choose app_owns_it or leave_alone.")
		}
	case "read_rows":
		if a.Hours < 0 || a.Hours > 2160 || len(a.Tables) < 1 || len(a.Tables) > 50 {
			return invalid("Request 1 to 50 tables for up to 2160 hours.")
		}
		for _, t := range a.Tables {
			if !qualified(t.Table) || len(t.Columns) == 0 {
				return invalid("Name a table and its columns.")
			}
			for _, col := range t.Columns {
				if !plain(col, 63) || col == "*" {
					return invalid("Name each column separately.")
				}
			}
		}
	default:
		return invalid("Choose one supported change.")
	}
	return nil
}

type Proposal struct {
	SQL, Undo, Target, Kind, Feature, Title string
	Finding                                 int
}

type Submission struct {
	Ask                                      Ask
	Actor, Principal, Database, Reason, Name string
	DatabaseID                               *int64
	Pool                                     *pgxpool.Pool
	Gate                                     policy.Gate
	// Existing resolves a live fix or a reviewed index drop. It never runs SQL supplied by an agent.
	Existing func(context.Context, Ask) (Proposal, error)
	Other    func(context.Context, Submission) (Answer, error)
}

func Decision(d policy.Decision) Answer {
	a := Answer{Verdict: "refuse", Reason: string(d.Reason),
		Text: "This change is blocked.", Fix: "Check the database permissions with its owner."}
	if a.Reason == "" {
		a.Reason = "change_blocked"
	}
	switch {
	case d.Verdict == policy.VerdictExecute || d.Verdict == policy.VerdictQueueApproval ||
		(d.Verdict == policy.VerdictObserveOnly && d.Reason == policy.ReasonAgentProposalRecorded):
		a.Verdict, a.Reason = "ask", "approval_required"
		a.Text, a.Fix = "A person must review this change.", "Use get_request_status to check the answer."
	case d.Verdict == policy.VerdictObserveOnly:
		a.Verdict = "tell"
		a.Text, a.Fix = permission.Words(permission.OnlyWatching)
	default:
		if text, fix, ok := permission.Explain(a.Reason); ok {
			a.Text, a.Fix = text, fix
		}
	}
	return a
}

func Submit(ctx context.Context, s Submission) (Answer, error) {
	if err := s.Ask.Validate(s.Reason); err != nil {
		return Answer{}, err
	}
	if s.Gate == nil || s.Pool == nil || s.Database == "" || s.Actor == "" {
		return Answer{}, errors.New("cannot confirm a change without a database and policy")
	}
	ctx = asklimit.Bind(ctx, s.Principal, s.Actor)
	if s.Ask.Kind == "read_rows" || s.Ask.Kind == "keep_hands_off" {
		return s.other(ctx)
	}
	p, err := s.prepare(ctx)
	if err != nil {
		return Answer{}, err
	}
	if p.SQL == "" {
		return Answer{Verdict: "tell", Reason: "no_change", Text: p.Title,
			Fix: "Check list_issues before requesting a change."}, nil
	}
	contract := &policy.ActionContract{ActionType: p.Kind, RiskTier: policy.RiskSafe,
		RollbackClass: policy.RollbackReversible}
	if p.Kind != "create_index_concurrently" {
		contract.RiskTier = policy.RiskHigh
	}
	result := s.Gate.Authorize(ctx, policy.ActionRequest{
		DatabaseID: s.DatabaseID, Contract: contract, Feature: p.Feature, SQL: p.SQL, TargetObjs: []string{p.Target},
	})
	a := Decision(result)
	if a.Verdict != "ask" {
		return a, nil
	}
	return s.enqueue(ctx, p, a)
}
