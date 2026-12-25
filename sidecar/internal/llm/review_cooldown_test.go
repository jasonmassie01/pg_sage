package llm

import (
	"errors"
	"reflect"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

type voterLedger struct {
	*ledgerBudget
	sample int
}

func (l voterLedger) ReviewSample() int { return l.sample }

// The transport must still enforce the same-slot, general-workload, provider
// and per-call caps. Parallel voters are covered by the modelpass HTTP test.
func TestReviewCooldownScopeAndBudgets(t *testing.T) {
	c, reqs := carbonWireClient(t, "gemini-4-carbon", carbonReviewURL+"/chat/completions/", "")
	cfg, _ := c.configSnapshot()
	cfg.CooldownSeconds = config.DefaultLLMCooldownSeconds
	c.Reconfigure(&cfg)
	ledger := &ledgerBudget{limit: 100000}
	opts := firstReviewOptions(t)
	_, opts.ProviderHash = c.ToolProfile()
	ctx := WithPurpose(t.Context(), PurposeReview)
	for _, tc := range []struct {
		sample int
		want   error
		hits   int
	}{
		{1, nil, 1},
		{1, ErrRequestCooldown, 1},
		{0, ErrRequestCooldown, 1},
		{-1, ErrRequestCooldown, 1},
		{6, ErrRequestCooldown, 1},
		{2, nil, 2},
		{2, ErrRequestCooldown, 2},
		{5, nil, 3},
		{3, ErrBudgetExhausted, 3},
		{3, nil, 4},
	} {
		opts.Budget = voterLedger{ledger, tc.sample}
		if tc.want == ErrBudgetExhausted {
			opts.Budget = voterLedger{&ledgerBudget{limit: 1}, 3}
		}
		_, err := c.ChatWithTools(ctx, userMsgs(), evidenceTools, opts)
		if !errors.Is(err, tc.want) || len(*reqs) != tc.hits || c.TokensUsedToday() != int64(31*tc.hits) {
			t.Fatalf("sample=%d error=%v hits=%d charged=%d", tc.sample, err,
				len(*reqs), c.TokensUsedToday())
		}
		if !reflect.DeepEqual((*reqs)[0], (*reqs)[len(*reqs)-1]) {
			t.Fatal("sample changed wire body")
		}
	}
	if spent, _ := ledger.snapshot(); spent != 124 {
		t.Fatalf("charged %d, want 124", spent)
	}
}

func TestUnrelatedWorkCannotUseReviewSlots(t *testing.T) {
	c, reqs := carbonWireClient(t, "other", "https://example.invalid/v1", "")
	cfg, _ := c.configSnapshot()
	cfg.CooldownSeconds = config.DefaultLLMCooldownSeconds
	c.Reconfigure(&cfg)
	opts := firstReviewOptions(t)
	_, opts.ProviderHash = c.ToolProfile()
	_, err := c.ChatWithTools(t.Context(), userMsgs(), evidenceTools, opts)
	if err != nil || len(*reqs) != 1 {
		t.Fatalf("initial dispatch: %v, hits=%d", err, len(*reqs))
	}
	ledger := &ledgerBudget{limit: 5000}
	for _, budget := range []Budgeter{nil, ledger, voterLedger{ledger, 2}} {
		opts.Budget = budget
		_, err = c.ChatWithTools(t.Context(), userMsgs(), evidenceTools, opts)
		if !errors.Is(err, ErrRequestCooldown) || len(*reqs) != 1 || c.TokensUsedToday() != 31 {
			t.Fatalf("unrelated cooldown bypassed: %v, hits=%d", err, len(*reqs))
		}
	}
}
