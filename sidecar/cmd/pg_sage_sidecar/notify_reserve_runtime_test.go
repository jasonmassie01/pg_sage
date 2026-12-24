package main

import (
	"testing"
	"time"
)

// The first route refresh reads the dispatcher's outbox. Exercise the real
// refresh worker with race detection and a fresh, initially empty route book.
func TestFleetReserveStartsWithTheControlOutbox(t *testing.T) {
	oldBook, oldSender := processBook.Load(), processSender.Load()
	t.Cleanup(func() {
		processBook.Store(oldBook)
		processSender.Store(oldSender)
	})
	newFleetReloadEnv(t, "ctl", "other")
	control := fleetMgr.GetInstance("ctl")
	if control == nil || control.Pool != pool {
		t.Fatal("fleet and login do not use the same control database")
	}
	d := sharedNotifyDispatcher(control.Pool)
	book := processBook.Load()
	if book == nil || book == oldBook || processSender.Load() != d || !d.AlertsFindings() {
		t.Fatal("control dispatcher did not start both notification paths")
	}
	until := time.Now().Add(10 * time.Second)
	for book.Age(time.Now()) < 0 {
		if time.Now().After(until) {
			t.Fatal("the initial reserve refresh never read the control outbox")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
