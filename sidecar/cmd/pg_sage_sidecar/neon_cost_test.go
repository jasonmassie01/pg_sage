package main

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNeonCostWarning(t *testing.T) {
	var warnings endpointWarnings
	if warnings.message(nil, 0) != "" {
		t.Fatal("nil pool reported a provider")
	}
	for _, h := range []string{"notneon.tech", "neon.tech.example", "db.neon.techexample"} {
		if msg := warnings.message(monitoredPoolConfig(t, h), time.Minute); msg != "" {
			t.Fatalf("host %q: %q", h, msg)
		}
	}
	pc := monitoredPoolConfig(t, "ep-sensitive.us-east-1.aws.NEON.TECH.")
	var wg sync.WaitGroup
	var seen atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if msg := warnings.message(pc, time.Minute); msg != "" {
				seen.Add(1)
				if !strings.Contains(msg, "Neon") || !strings.Contains(msg, "cost") || strings.Contains(msg, "sensitive") {
					t.Errorf("wrong warning: %q", msg)
				}
			}
		}()
	}
	wg.Wait()
	if seen.Load() != 1 {
		t.Fatalf("got %d warnings", seen.Load())
	}
}
