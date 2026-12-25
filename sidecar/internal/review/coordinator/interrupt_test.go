package coordinator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// blockingModel holds the model pass open until its context ends, so a test
// can interrupt an episode after the model reservation.
type blockingModel struct {
	calls   atomic.Int32
	entered chan struct{}
	once    sync.Once
}

func (m *blockingModel) ChatWithTools(ctx context.Context, _ []llm.Message, _ []llm.ToolSpec,
	_ llm.ToolOptions) (llm.ToolResult, error) {
	m.calls.Add(1)
	m.once.Do(func() { close(m.entered) })
	<-ctx.Done()
	return llm.ToolResult{}, ctx.Err()
}

func blockInModel(t *testing.T, c *Coordinator, id int64, parent context.Context) (
	*blockingModel, <-chan error) {
	t.Helper()
	c.Config.Review.ModelRuns = 1
	c.Platform, c.Version = "postgres", "17"
	m := &blockingModel{entered: make(chan struct{})}
	c.Model = modelpass.Deps{Model: m, ModelName: "controlled", Store: modelpass.NewStore(c.Pool)}
	done := make(chan error, 1)
	go func() { done <- c.Run(parent, rubric.Outcome{RunID: id}) }()
	select {
	case <-m.entered:
	case err := <-done:
		t.Fatalf("episode ended before its model call: %v", err)
	case <-time.After(2 * time.Minute):
		t.Fatal("episode never reached its model call")
	}
	return m, done
}

// A graceful shutdown or fleet removal cancels the leader's context. The
// episode must not settle a terminal 'failed' state: the next leader resumes it.
func TestParentCancelLeavesInvestigationResumable(t *testing.T) {
	c, id := fixture(t)
	parent, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	_, done := blockInModel(t, c, id, parent)
	shutdown()
	if err := <-done; err == nil {
		t.Fatal("an interrupted episode reported success")
	}
	ctx := t.Context()
	v := readEpisode(t, c, id, "investigating")
	for _, s := range v.Stages {
		if s.Name == "failure" {
			t.Fatalf("shutdown recorded a terminal failure: %+v", s)
		}
	}
	c.Owner = "next-leader"
	next, err := c.claim(ctx, 0)
	if err != nil || next == nil || next.RunID != id || next.Revision != v.Revision+1 {
		t.Fatalf("next leader could not resume %d at revision %d: %+v %v",
			id, v.Revision+1, next, err)
	}
}

type pollResult struct {
	ok  bool
	err error
}

// runWatch polls until the scripted results are used up plus a few more
// (which report ownership), or until the watch cancels.
func runWatch(t *testing.T, polls []pollResult) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	var n atomic.Int32
	owned := func(context.Context) (bool, error) {
		i := int(n.Add(1)) - 1
		if i >= len(polls) {
			return true, nil
		}
		return polls[i].ok, polls[i].err
	}
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() {
		watchOwner(ctx, cancel, stop, time.Millisecond, owned)
		close(finished)
	}()
	limit := time.After(10 * time.Second)
	for int(n.Load()) < len(polls)+3 && ctx.Err() == nil {
		select {
		case <-limit:
			t.Fatal("watch stopped polling")
		case <-time.After(time.Millisecond):
		}
	}
	close(stop)
	<-finished
	return ctx
}

func TestWatchToleratesTransientPollError(t *testing.T) {
	blip := errors.New("connection reset by peer")
	if ctx := runWatch(t, []pollResult{{err: blip}, {ok: true}}); ctx.Err() != nil {
		t.Fatalf("one failed poll cancelled the episode: %v", context.Cause(ctx))
	}
	if ctx := runWatch(t, []pollResult{{ok: true}, {}}); !errors.Is(context.Cause(ctx), ErrFence) {
		t.Fatalf("a definite loss of the claim must cancel with ErrFence: %v", context.Cause(ctx))
	}
	steady := make([]pollResult, 20)
	for i := range steady {
		steady[i].err = blip
	}
	ctx := runWatch(t, steady)
	if cause := context.Cause(ctx); !errors.Is(cause, blip) || errors.Is(cause, ErrFence) {
		t.Fatalf("persistent poll errors must cancel with their cause: %v", cause)
	}
}

// Pausing during the model pass forfeits the reserved pass. The resumed run
// must say so, without rebuilding the pack and generators or blaming the budget.
func TestResumeAfterReservedModelPassIsInterruptedNotBudget(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	m, done := blockInModel(t, c, id, ctx)
	if err := Control(ctx, c.Pool, c.Database, id, "pause"); err != nil {
		t.Fatal(err)
	}
	<-done
	paused := readEpisode(t, c, id, "waiting_operator")
	if err := Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	c.Owner = "replacement"
	if err := c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "inconclusive")
	if strings.Contains(v.Reason, "exhausted") || !strings.Contains(v.Reason, "interrupted") ||
		paused.RemainingCalls-v.RemainingCalls > 1 || m.calls.Load() != 1 {
		t.Fatalf("interrupted model pass: reason %q calls %d->%d model calls %d",
			v.Reason, paused.RemainingCalls, v.RemainingCalls, m.calls.Load())
	}
	assertStageFields(t, v, "decision", map[string]any{"skip_code": "model_pass_interrupted"})
	var packs int
	if err := c.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_stage_run
  WHERE run_id=$1 AND stage='pack' AND state='done'`, id).Scan(&packs); err != nil || packs != 1 {
		t.Fatalf("pack rebuilt after an interrupted model pass: %d %v", packs, err)
	}
}
