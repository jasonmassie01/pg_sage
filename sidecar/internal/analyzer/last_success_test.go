package analyzer

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestLastSuccessRejectsFailedAndOlderCycles(t *testing.T) {
	a := &Analyzer{}
	if !a.LastSuccess().IsZero() {
		t.Fatal("unstarted analyzer looked fresh")
	}
	base := time.Unix(100, 0)
	var group sync.WaitGroup
	for i := range 9 {
		group.Add(1)
		go func() { defer group.Done(); a.noteCycle(base.Add(time.Duration(i)*time.Second), nil) }()
	}
	group.Wait()
	a.noteCycle(base.Add(time.Hour), errors.New("no fresh evidence"))
	if !a.LastSuccess().Equal(base.Add(8 * time.Second)) {
		t.Fatalf("wrong clock %v", a.LastSuccess())
	}
}
