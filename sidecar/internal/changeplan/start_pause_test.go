package changeplan

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

// holdingExecutor is an executor whose switch and connections the test sets.
type holdingExecutor struct {
	StepExecutor
	stop  executor.StopRead
	ready error
}

func (h holdingExecutor) StopState(context.Context) (executor.StopRead, error) {
	return h.stop, nil
}

func (h holdingExecutor) ReadyToStart(context.Context, string) error { return h.ready }

// CHG-01: an unread switch pauses plans without claiming a stop, and too
// few connections pause them instead of failing a step.
func TestPlansPauseForTheRightReason(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exec        holdingExecutor
		stop, start string
	}{
		{"clear", holdingExecutor{stop: executor.StopClear}, "", ""},
		{"stopped", holdingExecutor{stop: executor.StopSet}, "emergency stop", ""},
		{"unknown", holdingExecutor{stop: executor.StopUnknown},
			"the stop switch cannot be read", ""},
		{"no connections", holdingExecutor{stop: executor.StopClear,
			ready: executor.ErrNoConnections}, "", "waiting for free connections"},
	} {
		cfg := EngineConfig{Executor: tc.exec, LogFn: func(string, string, ...any) {}}
		cfg.StopState = stopStateOf(cfg)
		e := &Engine{cfg: cfg}
		if got := e.stopPause(context.Background()); got != tc.stop {
			t.Errorf("%s: stop pause = %q, want %q", tc.name, got, tc.stop)
		}
		if got := e.startPause(context.Background()); got != tc.start {
			t.Errorf("%s: start pause = %q, want %q", tc.name, got, tc.start)
		}
	}
	if _, err := stopStateOf(EngineConfig{})(context.Background()); err == nil ||
		errors.Is(err, context.Canceled) {
		t.Errorf("no executor and no pool read as %v, want an error", err)
	}
}
