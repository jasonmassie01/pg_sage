package ask

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
)

type questionOutcome struct {
	mu      sync.Mutex
	problem *llm.AIProblem
}

func (o *questionOutcome) record(err error, retries int) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.problem = problemFor(err, retries)
}

func (o *questionOutcome) finish(a *Answer, stats *llm.QuestionStats) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a.Retries = stats.Retries()
	if o.problem != nil && a.Status != StatusAnswered {
		a.Problem = o.problem
		a.Text = render(*a)
	}
}

func problemFor(err error, retries int) *llm.AIProblem {
	if err == nil {
		return nil
	}
	var local *BudgetError
	var shared *llm.LimitReached
	switch {
	case errors.As(err, &local):
		p := llm.QuestionProblem("budget", 0)
		if local.Scope == BudgetScopeUser {
			p.Text = fmt.Sprintf("You used %d of %d tokens available to you today. "+
				"Your next question would exceed the limit. The ten built-in questions still work.",
				local.Used, local.Limit)
		} else {
			p.Text = fmt.Sprintf("This database has used %d of %d tokens today. "+
				"The ten built-in questions still work.", local.Used, local.Limit)
		}
		return p
	case errors.As(err, &shared):
		p := llm.QuestionProblem("budget", 0)
		p.Text += " The limit resets at " + shared.ResetsAt.UTC().Format("15:04 UTC") + "."
		return p
	case errors.Is(err, llm.ErrBudgetExhausted):
		return llm.QuestionProblem("budget", 0)
	case errors.Is(err, llm.ErrLLMDisabled):
		return llm.QuestionProblem("disabled", 0)
	case errors.Is(err, context.Canceled):
		return llm.QuestionProblem("cancelled", 0)
	case errors.Is(err, context.DeadlineExceeded):
		return llm.QuestionProblem("timeout", 0)
	}
	return llm.QuestionProblem(llm.ErrorClass(err), retries)
}

func answerProblem(a Answer) *llm.AIProblem {
	if a.Stop == agentloop.StopCancelled {
		return llm.QuestionProblem("cancelled", 0)
	}
	switch a.Status {
	case StatusNoModel:
		return llm.QuestionProblem("disabled", 0)
	case StatusNotObserved:
		return llm.QuestionProblem("no_evidence", 0)
	case StatusBudget:
		return llm.QuestionProblem("budget", 0)
	case StatusIncomplete:
		return llm.QuestionProblem("bounds", 0)
	}
	return nil
}
