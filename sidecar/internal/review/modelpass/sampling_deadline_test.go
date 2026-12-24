package modelpass

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// The provider obeys cancellation and blocks after its specified healthy responses.
// Fake time makes the serial and simultaneous deadline tests independent of CPU load.
type slowSamples struct {
	ready int32
	calls atomic.Int32
	reply llm.ToolResult
}

func (m *slowSamples) ChatWithTools(ctx context.Context, _ []llm.Message,
	_ []llm.ToolSpec, _ llm.ToolOptions) (llm.ToolResult, error) {
	if m.calls.Add(1) <= m.ready {
		return m.reply, nil
	}
	<-ctx.Done()
	return llm.ToolResult{}, ctx.Err()
}

func TestSamplingDeadlineLeavesTimeToRecordMajority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := input(t, "db1")
		model := &slowSamples{ready: 2, reply: native(keepRanked(t, in, "t_a"))}
		store := &memStore{}
		d := deps(model, store)
		d.Parallel = 1
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		d.SampleDeadline = start.Add(4 * time.Second)
		traces := 0
		d.RecordTrace = func(ctx context.Context, _ Trace) error {
			traces++
			return ctx.Err()
		}
		rep, err := Review(ctx, settings(3, "majority"), d, in)
		if err != nil || rep.ModelPass != report.PassDone || rep.RunsDone != 2 ||
			ids(rep.Ranked) != "t_a" || rep.Ranked[0].Votes != 2 {
			t.Fatalf("late third sample lost the completed votes: %+v %v", rep, err)
		}
		records := store.all()
		if traces != 3 || len(records) != 3 || records[2].Status != StatusFailed ||
			records[2].ErrorClass != "timeout" || time.Since(start) != 4*time.Second ||
			ctx.Err() != nil {
			t.Fatalf("clock=%s traces=%d records=%+v", time.Since(start), traces, records)
		}
	})
}

func TestSamplingDeadlinePreservesFallbackAndStopsNewCalls(t *testing.T) {
	for _, parallel := range []int{1, 3} {
		synctest.Test(t, func(t *testing.T) {
			in := input(t, "db1")
			model := &slowSamples{}
			store := &memStore{}
			d := deps(model, store)
			d.Parallel = parallel
			start := time.Now()
			d.SampleDeadline = start.Add(3 * time.Second)
			rep, err := Review(t.Context(), settings(3, "majority"), d, in)
			if err != nil || rep.ModelPass != report.PassFailed || rep.RunsDone != 0 ||
				rep.Consensus != report.ConsensusDeterministic ||
				len(rep.Ranked) != len(in.Candidates) || model.calls.Load() != int32(parallel) {
				t.Fatalf("fallback after %d requests: %+v %v", model.calls.Load(), rep, err)
			}
			if time.Since(start) != 3*time.Second || len(store.all()) != 3 {
				t.Fatalf("clock=%s records=%+v", time.Since(start), store.all())
			}
		})
	}
}

func TestSamplingDeadlineCannotDetachCaller(t *testing.T) {
	in := input(t, "db1")
	model := &slowSamples{}
	store := &memStore{}
	d := deps(model, store)
	d.SampleDeadline = time.Now().Add(time.Minute)
	d.RecordTrace = func(ctx context.Context, _ Trace) error { return ctx.Err() }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Review(ctx, settings(3, "majority"), d, in)
	if !errors.Is(err, context.Canceled) || model.calls.Load() != 0 || len(store.all()) != 0 {
		t.Fatalf("canceled owner: %v calls=%d rows=%d", err, model.calls.Load(), len(store.all()))
	}
}
