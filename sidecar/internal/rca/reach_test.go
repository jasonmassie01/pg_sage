package rca

import (
	"github.com/pg-sage/sidecar/internal/reach"
	"testing"
	"time"
)

// No shared mutable state. Persisting the result uses insertIncident's DB suite.
func TestArchiveOnlyAfterConfirmedRecovery(t *testing.T) {
	at := time.Now().UTC()
	status := reach.Status{Since: at, Open: true, Cause: reach.Password}
	if inc := NewOutageRecord("shop", status); inc != nil {
		t.Fatal("open outage marked closed")
	}
	status.Recovered = at.Add(2 * time.Minute)
	status.Checked = status.Recovered.Add(time.Minute)
	status.Open = false
	status.Closed = true
	inc := NewOutageRecord("shop", status)
	if inc == nil || inc.DatabaseName != "shop" || inc.ID == "" ||
		!inc.DetectedAt.Equal(at) || !inc.ResolvedAt.Equal(status.Recovered) ||
		len(inc.SignalIDs) != 1 || inc.SignalIDs[0] != "cannot_sign_in" ||
		len(inc.CausalChain) != 1 || inc.CausalChain[0].Signal != "cannot_sign_in" {
		t.Fatal(inc)
	}
}
