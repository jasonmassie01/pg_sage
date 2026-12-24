package optimizer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Pure scoring is independent of the history reader and its transaction.
func TestBeneficiaryAttribution(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := []QueryInfo{{QueryID: 2, QueryIDs: []int64{1, 2}, Change: true}, {QueryID: 3}}
	rates := verify.Series{
		1: {{Start: t0, Calls: 100, TotalMs: 1000}, {Start: t0.Add(time.Hour), Calls: 100, TotalMs: 1000}},
		3: {{Start: t0, Calls: 1000, TotalMs: 100000}},
	}
	costs := []readCost{{id: 2, before: 100, after: 1}, {id: 3, before: 100, after: 98}}
	w := scoreReads(q, costs, rates, 10)
	if len(w.Beneficiaries) != 1 || w.Beneficiaries[0].QueryID != 1 ||
		w.Beneficiaries[0].CallsPerDay != 480 || w.SavedMsPerDay != 4560 {
		t.Errorf("unrelated statement or wrong divisor: %+v", w)
	}
	if w.Rejection() == "" {
		t.Error("insufficient gain accepted")
	}
	if empty := scoreReads(q, costs, rates, 0); len(empty.Beneficiaries) != 0 {
		t.Error("no history counted")
	}
	w.SavedMsPerDay = 96000
	w.WriteMsPerDay = 864000
	if w.Rejection() == "" {
		t.Error("writes exceed savings")
	}
	w.WriteMsPerDay = 48000
	if why := w.Rejection(); why != "" {
		t.Fatalf("break-even pair refused %s", why)
	}
}

func TestDisplacedEntryFraction(t *testing.T) {
	q := []QueryInfo{{Text: "update t set note=$1 where key=$2", Calls: 100},
		{Text: `UPDATE t SET "x" = $1, note = 'key=$1' WHERE id=$2`, Calls: 300}}
	if got := ChangedFraction(q, []string{"key"}); got != 0 {
		t.Error("predicate treated as write")
	}
	if got := ChangedFraction(q, []string{"x"}); got != .75 {
		t.Error("wrong share", got)
	}
	if got := ChangedFraction(nil, []string{"x"}); got != 1 {
		t.Error("unknown is not safe")
	}
}
