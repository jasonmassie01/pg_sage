package changeplan

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// judge reads judging step s's verdict and carries out its outcome
// action: keep, revert_step or revert_to_checkpoint (the reverts run after
// the commit, through RevertTo) or halt_ask. A step the verifier already
// rolled back is recorded reverted and never rolled back again. A pending
// verdict before the deadline waits; a failed read waits too (logged).
func (e *Engine) judge(ctx context.Context, tx pgx.Tx, p Plan, s Step) (followUp, error) {
	if s.Runtime.ActionLogID == nil {
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateHalted, stepWrite{reason: "the step has no action to judge"})
	}
	now := e.cfg.Now()
	if err := verifyApproval(ctx, tx, p.ID, s.ID); err != nil {
		if errors.Is(err, ErrHashMismatch) || errors.Is(err, ErrNotApproved) {
			return nil, e.void(ctx, tx, p, err)
		}
		return nil, fmt.Errorf("check plan before judging: %w", err)
	}
	v := e.readStepVerdict(ctx, tx, p, s, now)
	o, byVerifier, done := judgeOutcome(s, v, now)
	failedRollback := v.ActionOutcome == "rollback_failed"
	if !done && !failedRollback {
		return nil, nil
	}
	w := stepWrite{verdict: o, verdictAt: &now, claim: true,
		detail: map[string]any{"verifier_verdict": v.Verdict,
			"action_outcome": v.ActionOutcome,
			"contract_hash":  p.PlanHash, "measurement": v.Detail}}
	// A failed rollback is final even when measurement is pending. Never
	// run the verdict's keep or revert action against a failed recovery.
	if failedRollback {
		w.kind, w.reason = EventVerdict, "the action log records a failed rollback"
		if o != OutcomeRegressed {
			w.verdict = OutcomeUnverifiable
		}
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging, StateFailed, w)
	}
	if w.reason = unknownVerdict(v.Verdict); w.reason != "" {
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateHalted, w)
	}
	if byVerifier {
		w.reason = ReasonRevertedByVerifier
		if v.Verdict == "" || v.Verdict == "pending" {
			w.reason = ReasonRevertedOutside
		}
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateReverted, w)
	}
	return e.applyVerdict(ctx, tx, p, s, w)
}

func (e *Engine) applyVerdict(ctx context.Context, tx pgx.Tx, p Plan, s Step,
	w stepWrite) (followUp, error) {
	o := w.verdict
	switch act := s.ActionFor(o); act {
	case ActionKeep:
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateKept, w)
	case ActionRevertStep, ActionRevertToCheckpoint:
		w.reason = fmt.Sprintf("verdict %s: %s", o, act)
		if err := e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateReverting, w); err != nil {
			return nil, err
		}
		s.Runtime.State, s.Runtime.Verdict = StateReverting, o
		return func(ctx context.Context) error { return e.RevertTo(ctx, p, s, act) }, nil
	default:
		// halt_ask: a person decides.
		w.reason = fmt.Sprintf("verdict %s asks a person (%s)", o, act)
		return nil, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateJudging,
			StateHalted, w)
	}
}

// verifierVerdicts are the stored verifier outcomes the plan maps
// (MapVerifierOutcome), plus "" and "pending" while undecided.
var verifierVerdicts = map[string]bool{"": true, "pending": true, "improved": true,
	"neutral": true, "regressed": true, "insufficient_evidence": true,
	"unverifiable": true, "expired": true}

// unknownVerdict is why a verifier verdict outside that vocabulary halts
// its step ("" for a known one): any other string halts the plan whatever
// the step's on_inconclusive says, even if the action was rolled back
// (plan-01a's rule, fail closed).
func unknownVerdict(verdict string) string {
	if verifierVerdicts[verdict] {
		return ""
	}
	return fmt.Sprintf("unknown verifier verdict %q: a person decides", truncate(verdict, 100))
}
