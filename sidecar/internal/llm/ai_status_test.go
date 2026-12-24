package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestQuestionFailureClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code, msg string
		can       bool
	}{
		{"server", "tried twice", true}, {"transport", "tried twice", true}, {"rate", "tried twice", true},
		{"timeout", "in part", true}, {"auth", "key", false}, {"caller", "request", false},
		{"budget", "limit", false}, {"unknown", "answer", true}, {"", "answer", true},
	} {
		p := QuestionProblem(tc.code, 1)
		if p.Retry != tc.can || !strings.Contains(p.Text, tc.msg) || strings.Contains(p.Text, "provider_error") {
			t.Errorf("%s gave %+v", tc.code, p)
		}
	}
	if strings.Contains(QuestionProblem("rate", 0).Text, "twice") {
		t.Fatal("invented a retry")
	}
}

func TestQuestionRetryOnActualHTTP(t *testing.T) {
	for _, tc := range []struct{ first, last, count int }{{503, 200, 2}, {503, 503, 2}, {401, 401, 1}, {400, 400, 1}} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "0")
			if calls.Add(1) == 1 {
				w.WriteHeader(tc.first)
				return
			}
			w.WriteHeader(tc.last)
		}))
		c := &Client{httpClient: srv.Client()}
		ctx, stats := WithQuestion(context.Background())
		cfg := config.LLMConfig{Endpoint: srv.URL, Model: "fixture"}
		reply, err := c.post(ctx, ctx, cfg, []byte("{}"), 1, "fixture")
		srv.Close()
		if err != nil || reply.status != tc.last || int(calls.Load()) != tc.count ||
			stats.Retries() != tc.count-1 {
			t.Fatalf("%d -> %d, calls=%d, stats=%d, err=%v", tc.first, reply.status, calls.Load(), stats.Retries(), err)
		}
	}
}

func TestPersonCanProbeOnlyOnceDuringPause(t *testing.T) {
	c := &Client{logFn: noopLog, state: breakerOpen, openedAt: time.Now(), cooldown: time.Minute}
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if probe, err := c.admitQuestion(); err == nil && probe {
				accepted.Add(1)
				c.endProbe(probe)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("admitted %d probes", accepted.Load())
	}
	c.recordSuccess()
	if probe, err := c.admitQuestion(); err != nil || probe {
		t.Fatalf("did not close: %v %v", probe, err)
	}
}

func TestQuestionDeadlineAndCharges(t *testing.T) {
	ctx, done := context.WithTimeout(context.Background(), 19*time.Second)
	defer done()
	if questionRetry(ctx, 503, nil) || questionRetry(context.Background(), 400, nil) ||
		!questionRetry(context.Background(), 503, nil) {
		t.Fatal("retry boundary")
	}
	if FailureTokens(errors.New("unknown"), 90) != 0 || FailureTokens(context.DeadlineExceeded, 90) != 90 {
		t.Fatal("failed call billed incorrectly")
	}
}
