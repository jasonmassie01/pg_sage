package llm

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

type AIProblem struct {
	Code  string `json:"code"`
	Text  string `json:"text"`
	Retry bool   `json:"retry"`
}

// QuestionStats belongs to a single request, including all its tool calls.
// The client stores neither text nor a per-user error history.
type QuestionStats struct{ retries atomic.Int32 }
type questionKey struct{}

func WithQuestion(ctx context.Context) (context.Context, *QuestionStats) {
	q := new(QuestionStats)
	return context.WithValue(ctx, questionKey{}, q), q
}

func (q *QuestionStats) Retries() int { return int(q.retries.Load()) }

func question(ctx context.Context) *QuestionStats {
	q, _ := ctx.Value(questionKey{}).(*QuestionStats)
	return q
}

func questionRetry(ctx context.Context, status int, err error) bool {
	if ctx.Err() != nil || !fitsDeadline(ctx, 20*time.Second) {
		return false
	}
	return retryableStatus(status) || ErrorClass(err) == "transport"
}

// One operator question can test recovery during the pause. Concurrent
// questions and background work cannot create a burst of test calls.
func (c *Client) admitQuestion() (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == breakerClosed {
		return false, nil
	}
	if c.state == breakerHalfOpen || time.Since(c.lastQuestionProbe) < 10*time.Second {
		return false, c.openErrorLocked()
	}
	c.lastQuestionProbe = time.Now()
	c.state = breakerHalfOpen
	return true, nil
}

func FailureTokens(err error, prompt int) int {
	if ErrorClass(err) == "timeout" || errors.Is(err, context.DeadlineExceeded) {
		return max(0, prompt)
	}
	return 0
}

func QuestionSeconds(cfg *config.Config, seconds int) int {
	if seconds <= 0 {
		seconds = config.DefaultAskMaxSecondsPerQuestion
	}
	if cfg != nil && IsThinkingModel(cfg.LLM.Model) &&
		seconds == config.DefaultAskMaxSecondsPerQuestion && !cfg.IsExplicit("ask.max_seconds_per_question") {
		return 180
	}
	return seconds
}

func QuestionProblem(code string, retries int) *AIProblem {
	p := &AIProblem{Code: code, Retry: true}
	switch code {
	case "server", "rate", "transport":
		p.Text = "The AI service did not answer. This call was not counted."
		if retries > 0 {
			p.Text = "The AI service did not answer. pg_sage tried twice. This was not counted."
		}
	case "timeout":
		p.Text = "The model did not answer in time. A shorter question can help. " +
			"This was counted in part because the service may bill it."
	case "auth":
		p.Text, p.Retry = "The AI service refused the key. An admin can enter a new one.", false
	case "caller":
		p.Text, p.Retry = "The AI service refused the request. Check the model and its tool support.", false
	case "budget":
		p.Text, p.Retry = "Today's AI limit is used up. The ten built-in questions still work.", false
	case "disabled":
		p.Text, p.Retry = "Connect a model in Settings or choose a built-in question.", false
	case "cancelled":
		p.Text = "The question was cancelled. Check any actions below before asking again."
	case "bounds":
		p.Text = "pg_sage could not finish. Ask about one table or one query."
	default:
		p.Text = "pg_sage could not verify an answer. Ask about one table or one query."
	}
	return p
}
