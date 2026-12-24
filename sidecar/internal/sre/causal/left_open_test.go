package causal

import "testing"

// Pure observations. The application name is only a label, never a target.
func TestLeftOpenIncludesFailedTransactionsButNotAnotherDatabase(t *testing.T) {
	d := DiagnoseConnections([]Observation{connObs("E1", t0, 92,
		group{app: "shop_web", state: "idle in transaction", n: 45},
		group{app: "shop_web", state: "idle in transaction (aborted)", n: 35},
		group{app: "admin", state: "idle", n: 12})})
	h := requireStatus(t, d, LeftOpen, StatusRoot)
	if h.Subject != "application \"shop_web\"" || h.Confidence < .85 {
		t.Fatal(h)
	}
	d = DiagnoseConnections([]Observation{connObs("E2", t0, 92,
		group{app: "hidden", state: "idle in transaction", n: 80, otherDB: true})})
	if d.Root != nil {
		t.Fatal("attributed another database", d)
	}
}
