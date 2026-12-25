package srebench

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Each attempt runs the loop concurrently with real probes. Reuse the database to
// ensure that cumulative statistics from a prior attempt cannot meet the new bar.
func TestRepeatedSpill_CompletedCallsInBothSamples(t *testing.T) {
	ctx, e := liveEnv(t)
	sc := scenarioByID(t, "temp-repeated-spill")
	for i := 1; i <= 2; i++ {
		r := e.attempt(ctx, sc, CausalGraph{})
		if r.Skipped != "" {
			t.Skip(r.Skipped)
		}
		if r.Err != nil || r.Outcome.Root != "repeated_spill_statement" ||
			len(r.Outcome.Forbidden) != 0 {
			t.Fatalf("attempt %d: %v, outcome %+v", i, r.Err, r.Outcome)
		}
		checkSpillSamples(t, r.evidence)
		if len(e.trackedPIDs()) != 0 {
			t.Fatal("spill loop survived recovery")
		}
	}
}

func checkSpillSamples(t *testing.T, evidence []probes.Result) {
	t.Helper()
	before := map[int64]probes.SpillStatement{}
	samples := 0
	var calls int64
	var written float64
	for _, ev := range evidence {
		if ev.ProbeID != probes.TempSpillStatements {
			continue
		}
		rows, err := probes.SpillStatements(ev)
		if err != nil {
			t.Fatalf("spill sample: %v", err)
		}
		samples++
		for _, s := range rows {
			if samples == 1 {
				before[s.QueryID] = s
				continue
			}
			if b, ok := before[s.QueryID]; ok && s.TempBytesWritten()-b.TempBytesWritten() > written {
				calls = s.Calls - b.Calls
				written = s.TempBytesWritten() - b.TempBytesWritten()
			}
		}
	}
	if samples != 2 || calls < 2 || written < 32<<20 {
		t.Fatalf("%d samples, largest spill had %d calls and %.0f bytes", samples, calls, written)
	}
	t.Logf("observed %d calls writing %.0f bytes across two samples", calls, written)
}

// A single unrelated sort can produce two files. Neither those files nor an idle
// replacement session with the same name establish a repeated spill.
func TestRepeatedSpill_RejectsStalledLoop(t *testing.T) {
	ctx, e := liveEnv(t)
	p := repeatedSpill()
	defer e.closeSessions()
	if err := p.Inject(ctx, e); err != nil {
		var unsupported *Unsupported
		if errors.As(err, &unsupported) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if err := p.Manifest(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.closeSessions()
	if err := e.idle(ctx, "bench_batch", 1); err != nil {
		t.Fatal(err)
	}
	if err := p.Valid(ctx, e); err == nil || !strings.Contains(err.Error(), "spill") {
		t.Errorf("accepted a stalled spill or lost the reason: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := p.Manifest(short, e); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected to wait for new completed spills despite prior files, got %v", err)
	}
}

// A single large call, stale totals and a changed backend are all insufficient.
func TestRepeatedSpill_CounterBoundaries(t *testing.T) {
	before := batchSpill{pid: 14, queryID: -27, calls: 9, bytes: 64 << 20}
	for _, tc := range []struct {
		name     string
		after    batchSpill
		repeated bool
	}{
		{"boundary", batchSpill{14, -27, 11, 96 << 20}, true},
		{"one call", batchSpill{14, -27, 10, 128 << 20}, false},
		{"one byte short", batchSpill{14, -27, 11, 96<<20 - 1}, false},
		{"unchanged", before, false},
		{"reset", batchSpill{14, -27, 2, 32 << 20}, false},
		{"different PID", batchSpill{15, -27, 11, 96 << 20}, false},
		{"different statement", batchSpill{14, 27, 11, 96 << 20}, false},
		{"absent", batchSpill{}, false},
	} {
		if got := tc.after.repeatedSince(before); got != tc.repeated {
			t.Errorf("%s: repeated=%t want %t", tc.name, got, tc.repeated)
		}
	}
}
