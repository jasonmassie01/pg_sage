package llm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

type LimitReached struct {
	Group, Database string
	Used, Limit     int64
	ResetsAt        time.Time
	By              string
}

func (e *LimitReached) Error() string {
	return fmt.Sprintf("AI %s allowance reached (%d used or held, limit %d). Resets %s.",
		e.Group, e.Used, e.Limit, e.ResetsAt.Format("2 Jan 15:04 UTC"))
}
func (e *LimitReached) Unwrap() error { return ErrBudgetExhausted }

func groupOf(purpose string) string {
	switch purpose {
	case "ask", "explain", "probe", "runbook_compile", "agent_loop":
		return "people"
	case "rca_narration", "rca_tier2", "sre", "sre_investigation":
		return "incidents"
	default:
		return "background"
	}
}

func percent(limit, rate int64) int64 { return (limit/100)*rate + (limit%100)*rate/100 }

func line(group string, limit int64) int64 {
	switch group {
	case "incidents":
		return limit
	case "people":
		return percent(limit, 85)
	default:
		return percent(limit, 60)
	}
}

type dbSpend struct{ used, held int64 }

func (b *Budget) SetDatabases(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.multiple = n > 1
}

func (b *Budget) account(db string) *dbSpend {
	if b.accounts == nil {
		b.accounts = make(map[string]*dbSpend)
	}
	if b.accounts[db] == nil {
		b.accounts[db] = &dbSpend{}
	}
	return b.accounts[db]
}

func (b *Budget) clearAccounts() {
	for db, a := range b.accounts {
		a.used = 0
		if a.held == 0 {
			delete(b.accounts, db)
		}
	}
}

// RestoreDatabase only populates the secondary fairness counter. The process
// rollup already includes these tokens. Old ledgers do not split by purpose,
// so their database totals conservatively restrict background work only.
func (b *Budget) RestoreDatabase(day time.Time, db string, tokens int64) {
	if b == nil || db == "" || tokens <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rolloverLocked()
	if b.day == budgetDay(day) {
		b.account(db).used += tokens
	}
}

func (b *Budget) blocked(group, db string, used, limit int64) error {
	return &LimitReached{Group: group, Database: db, Used: used, Limit: limit,
		ResetsAt: dayStart(b.day).AddDate(0, 0, 1), By: "limit"}
}

// Hold atomically reserves the estimate before provider IO. An overrun counts
// in full. A release can be called more than once, including on error paths.
func (b *Budget) Hold(ctx context.Context, db string, tokens int64) (func(int64), error) {
	if tokens < 0 {
		return nil, errors.New("negative AI token estimate")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b == nil {
		return func(int64) {}, nil
	}
	group := groupOf(PurposeOf(ctx))
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rolloverLocked()
	used := saturated(b.used, b.reserved)
	limit := line(group, b.ceiling)
	if tokens > math.MaxInt64-used || b.ceiling > 0 && tokens > limit-used {
		return nil, b.blocked(group, "", used, limit)
	}
	var account *dbSpend
	if group == "background" && db != "" {
		account = b.account(db)
		subtotal := saturated(account.used, account.held)
		if b.multiple && b.ceiling > 0 && tokens > limit/2-subtotal {
			return nil, b.blocked(group, db, subtotal, limit/2)
		}
		account.held += tokens
	}
	b.reserved += tokens
	var once sync.Once
	return func(actual int64) {
		once.Do(func() { b.closeHold(tokens, max(actual, 0), account) })
	}, nil
}

func saturated(a, b int64) int64 {
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

func (b *Budget) closeHold(held, actual int64, account *dbSpend) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rolloverLocked()
	b.reserved -= held
	b.used = saturated(b.used, actual)
	if account != nil {
		account.held -= held
		account.used = saturated(account.used, actual)
	}
}
