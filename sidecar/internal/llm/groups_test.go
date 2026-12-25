package llm

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedReserveAndRefusals(t *testing.T) {
	b := NewBudget()
	b.SetCeiling(100000, "limit")
	for _, tc := range []struct {
		purpose string
		size    int64
		blocked string
	}{
		{"unknown", 60000, ""}, {"query_tuning", 1, "background"},
		{"ask", 25000, ""}, {"ask", 1, "people"}, {"sre", 15000, ""}, {"rca_tier2", 1, "incidents"},
	} {
		release, err := b.Hold(WithPurpose(t.Context(), tc.purpose), "a", tc.size)
		if tc.blocked != "" {
			var limit *LimitReached
			if !errors.Is(err, ErrBudgetExhausted) || !errors.As(err, &limit) ||
				limit.Group != tc.blocked || !limit.ResetsAt.After(time.Now()) {
				t.Fatalf("%+v refusal = %v", tc, err)
			}
			continue
		}
		if err != nil || release == nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		release(tc.size)
		release(tc.size)
	}
	if s := b.Status(); s.Used != 100000 || s.Reserved != 0 {
		t.Fatalf("totals %+v", s)
	}
}

func TestSharedReserveConcurrentAndReset(t *testing.T) {
	b := NewBudget()
	b.SetCeiling(100000, "limit")
	var total atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := []string{"sre", "ask", "review"}[i%3]
			done, err := b.Hold(WithPurpose(t.Context(), p), "orders", 1000)
			if err != nil {
				if !errors.Is(err, ErrBudgetExhausted) {
					t.Errorf("hold: %v", err)
				}
				return
			}
			total.Add(1000)
			done(1000)
		}()
	}
	wg.Wait()
	s := b.Status()
	if s.Used != total.Load() || s.Used > 100000 || s.Used < 60000 || s.Reserved != 0 {
		t.Fatalf("sum %d, actual %+v", total.Load(), s)
	}
	b.Reset()
	b.SetDatabases(2)
	done, err := b.Hold(t.Context(), "a", 30000)
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	var limit *LimitReached
	if _, err = b.Hold(t.Context(), "a", 1); !errors.As(err, &limit) || limit.Database != "a" {
		t.Fatalf("busy neighbor not isolated: %v", err)
	}
	other, err := b.Hold(t.Context(), "b", 30000)
	if err != nil {
		t.Fatalf("other database: %v", err)
	}
	other(0)
	done(34000)
	if got := b.Status(); got.Used != 34000 || got.Reserved != 0 {
		t.Errorf("overspend %+v", got)
	}
	if _, err = b.Hold(t.Context(), "b", -1); err == nil {
		t.Error("negative estimate admitted")
	}
}

func TestRestoredBackgroundUsageDoesNotBlockQuestions(t *testing.T) {
	b := NewBudget()
	b.SetCeiling(100000, "limit")
	b.SetDatabases(2)
	b.RestoreDatabase(time.Now(), "a", 30000)
	if _, err := b.Hold(t.Context(), "a", 1); !errors.Is(err, ErrBudgetExhausted) {
		t.Errorf("lost background usage: %v", err)
	}
	done, err := b.Hold(WithPurpose(t.Context(), "ask"), "a", 1000)
	if err != nil {
		t.Fatal(err)
	}
	done(800)
	if got := b.Status(); got.Used != 800 {
		t.Fatalf("counted restored usage twice %+v", got)
	}
}
