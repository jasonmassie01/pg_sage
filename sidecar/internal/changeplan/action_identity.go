package changeplan

import (
	"errors"
	"fmt"

	"github.com/pg-sage/sidecar/internal/executor"
)

const (
	CodeActionTypeMismatch = "action_type_mismatch"
	CodeUnboundSession     = "unbound_session"
)

var (
	errActionMismatch = errors.New("SQL and plan action disagree")
	errUnboundSession = errors.New("plan cannot pin a session and query")
)

// ActionIssue is safe to show without a SQL excerpt. Only use the executor's
// known vocabulary in the message. A plan's declaration is untrusted input.
func ActionIssue(s Step) string {
	_, issue := actionProblem(s)
	return issue
}

func actionProblem(s Step) (string, string) {
	if s.Kind != KindAction {
		return "", ""
	}
	actual := executor.ActionTypeForSQL(s.ProposedSQL)
	if _, ok := executor.ContractForActionType(actual); !ok {
		return CodeActionTypeMismatch, "No executor contract matches this SQL. Rebuild the plan."
	}
	if actual != s.ActionType {
		return CodeActionTypeMismatch, fmt.Sprintf("SQL resolves to %s and differs from the "+
			"declared action. Rebuild the plan.", actual)
	}
	// A finding may be refreshed under the same ID and process number.
	// Its latest sample cannot stand in for the target seen by the reviewer.
	if sessionAction(actual) || (s.RollbackSQL != "" &&
		sessionAction(executor.ActionTypeForSQL(s.RollbackSQL))) {
		return CodeUnboundSession, "A plan cannot identify the original session and query. " +
			"Inspect the current blocker in incident response and rebuild the plan without signals."
	}
	return "", ""
}

func sessionAction(action string) bool {
	return action == "cancel_backend" || action == "terminate_backend"
}

// A fingerprint can match a pre-upgrade record with a misleading declaration.
// Before authorizing work, check every action. Recording an existing outcome
// does not dispatch a new signal, even on an older plan.
func verifyActionIdentity(p Plan, judging int64, denied error) error {
	if judging == 0 {
		if err := p.checkRefreshStatements(); err != nil {
			return fmt.Errorf("%w: %w", denied, err)
		}
	}
	for _, s := range p.Steps {
		if judging != 0 && judging != s.ID {
			continue
		}
		code, issue := actionProblem(s)
		if issue == "" || (judging != 0 && code == CodeUnboundSession) {
			continue
		}
		reason := errActionMismatch
		if code == CodeUnboundSession {
			reason = errUnboundSession
		}
		return fmt.Errorf("%w: %w at step %d. %s", denied, reason, s.Ordinal, issue)
	}
	return nil
}
