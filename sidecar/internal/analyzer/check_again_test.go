package analyzer

import (
	"context"
	"errors"
	"testing"
)

func TestCheckAgainWaitsForAnalyzerLoopOrCancellation(t *testing.T) {
	t.Parallel()
	a := &Analyzer{checkAgain: make(chan chan error, 1)}
	if err := new(Analyzer).CheckAgain(context.Background()); err == nil {
		t.Fatal("missing analyzer")
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := a.CheckAgain(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	fresh := &Analyzer{checkAgain: make(chan chan error, 1)}
	done := make(chan error, 1)
	go func() { done <- fresh.CheckAgain(context.Background()) }()
	request := <-fresh.checkAgain
	select {
	case <-done:
		t.Fatal("reported completion before the cycle ended")
	default:
	}
	request <- nil
	if err := <-done; err != nil {
		t.Errorf("cycle did not finish: %v", err)
	}
}

func TestCheckAgainReportsSkippedWorkAndStopsWaiting(t *testing.T) {
	a := &Analyzer{checkAgain: make(chan chan error, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.CheckAgain(ctx) }()
	request := <-a.checkAgain
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled while waiting: %v", err)
	}
	select {
	case request <- nil:
	default:
		t.Fatal("an abandoned request blocked the analyzer")
	}
	go func() { done <- a.CheckAgain(t.Context()) }()
	request = <-a.checkAgain
	request <- errNoSnapshot
	if err := <-done; !errors.Is(err, errNoSnapshot) {
		t.Fatalf("skipped analysis was reported as successful: %v", err)
	}
}

func TestReviewSignalCoalescesUntilRead(t *testing.T) {
	a := &Analyzer{reviewReady: make(chan struct{}, 1)}
	a.signalReview()
	a.signalReview()
	select {
	case <-a.ReviewReady():
	default:
		t.Fatal("lost the first analysis completion")
	}
	select {
	case <-a.ReviewReady():
		t.Fatal("duplicate wake")
	default:
	}
}
