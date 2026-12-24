package ask

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
)

func TestStoppedQuestionCostsAndText(t *testing.T) {
	t.Parallel()
	for _, err := range []error{llm.ErrBudgetExhausted, llm.ErrLLMDisabled, errors.New("provider error")} {
		if n := usedTokens(llm.ToolResult{}, err, 7000); n != 0 {
			t.Errorf("billed %d", n)
		}
	}
	if n := usedTokens(llm.ToolResult{}, context.DeadlineExceeded, 3000); n != 3000 {
		t.Fatalf("timeout charged %d", n)
	}
	p := problemFor(&BudgetError{Scope: BudgetScopeUser, Used: 3, Limit: 4}, 0)
	if p.Retry || !strings.Contains(p.Text, "3 of 4") {
		t.Errorf("limit: %+v", p)
	}
}

func TestReasoningQuestionKeepsExplicitLimit(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LLM.Model = "o3"
	d := Deps{Database: "db", Pool: lazyPool(t), Settings: cfg, Config: cfg.Ask}
	s, err := New(d)
	if err != nil || s.d.Budget.StepTimeout != 120*time.Second || s.d.Budget.Wall != 180*time.Second {
		t.Fatalf("reasoning budget %v, %v", s, err)
	}
	d.Config.MaxSecondsPerQuestion = 40
	s, err = New(d)
	if err != nil || s.d.Budget.Wall != 40*time.Second {
		t.Fatalf("explicit budget %v, %v", s, err)
	}
}
