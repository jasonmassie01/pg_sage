package logwatch

import (
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/signalid"
)

func TestUrgentLogWarningsLeaveOrdinarySignalsBuffered(t *testing.T) {
	fan := NewLogFanout(&FileWatcher{})
	sub := fan.Subscribe("billing")
	if got := sub.DrainCritical(); len(got) != 0 {
		t.Fatalf("empty subscriber returned %d urgent events", len(got))
	}
	lock := &rca.Signal{ID: signalid.LogLockTimeout, Severity: "warning"}
	timeout := &rca.Signal{ID: signalid.LogStatementTimeout, Severity: "warning"}
	info := &rca.Signal{ID: signalid.LogStatementTimeout, Severity: "info"}
	slot := &rca.Signal{ID: signalid.LogReplicationSlotInactive, Severity: "warning"}
	disk := &rca.Signal{ID: signalid.LogDiskFull, Severity: "critical"}
	other := &rca.Signal{ID: rca.SignalLogWatcherOverloaded, Severity: "warning"}
	injectSignals(fan, []*rca.Signal{lock, timeout, info, disk, slot, other, timeout})
	want := []*rca.Signal{timeout, disk, slot, timeout}
	if got := sub.DrainCritical(); !slices.Equal(got, want) {
		t.Fatalf("urgent drain = %v, want %v in source order", got, want)
	}
	if signalPriority(slot) != 2 || signalPriority(timeout) != 2 {
		t.Fatal("fast delivery changed warning priority")
	}
	if got := sub.DrainCritical(); len(got) != 0 {
		t.Fatalf("repeated urgent drain returned %d events", len(got))
	}
	if got := sub.Drain(); !slices.Equal(got, []*rca.Signal{lock, info, other}) {
		t.Fatalf("ordinary drain lost or repeated a signal: %v", got)
	}
}

func TestUrgentLogConcurrentDrainsTakeEachWarningOnce(t *testing.T) {
	fan := NewLogFanout(&FileWatcher{})
	sub := fan.Subscribe("billing")
	warning := &rca.Signal{ID: signalid.LogReplicationSlotInactive, Severity: "warning"}
	injectSignals(fan, []*rca.Signal{warning})
	start := make(chan struct{})
	results := make(chan []*rca.Signal, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			results <- sub.DrainCritical()
		}()
	}
	close(start)
	got := append(<-results, (<-results)...)
	if len(got) != 1 || got[0] != warning || len(sub.Drain()) != 0 {
		t.Fatalf("concurrent urgent drains = %v, want the one slot warning", got)
	}
}
