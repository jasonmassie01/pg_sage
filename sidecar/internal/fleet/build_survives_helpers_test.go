package fleet

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

type syncLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *syncLog) add(component, format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, component+": "+fmt.Sprintf(format, args...))
}

func (l *syncLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func (l *syncLog) has(s string) bool { return strings.Contains(l.text(), s) }

// attachTestPools gives inst the pools buildDatabaseRuntime gives it.
func attachTestPools(t *testing.T, inst *DatabaseInstance) {
	t.Helper()
	pools, err := OpenPools(context.Background(), inst.Pool, inst.ActionPool)
	if err != nil {
		t.Fatalf("open the pools: %v", err)
	}
	t.Cleanup(pools.Close)
	inst.Control, inst.Lease, inst.Change = pools.Control, pools.Lease, pools.Change
	inst.Guard = pools.Guard
	inst.Executor.WithActionPool(inst.ActionPool).WithPools(executor.Pools{
		Control: pools.Control, Lease: pools.Lease, Change: pools.Change})
}
