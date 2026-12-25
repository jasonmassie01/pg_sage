package verify

import (
	"math"
	"testing"
	"time"
)

func decisionSample(calls, mean, blocks float64) IndexSample {
	n := int64(math.Round(calls))
	return IndexSample{n, mean, .002 * mean, blocks, min(24, int(n))}
}

func decisionInput(hours float64, scans int64, purpose string, rows ...[6]float64) IndexLook {
	l := IndexLook{Hours: hours, Age: hours, FullDay: hours >= 24, Valid: true,
		Scans: scans, Purpose: purpose}
	for i, row := range rows {
		r := []string{RoleBeneficiary, RoleWrite, RoleRead}[int(row[0])]
		prev := decisionSample(hours*row[1], row[2], row[4])
		next := decisionSample(hours*row[1], row[3], row[5])
		l.Stmts = append(l.Stmts, IndexStmt{int64(i + 1), r, scans > 0 && r != RoleWrite, prev, next})
	}
	return l
}

// One frozen corpus. A verdict about apparent waste is never authority to remove it.
func TestIndexDecisionReferenceWorkloads(t *testing.T) {
	t.Parallel()
	type row = [6]float64
	fast := row{0, 6000, 500, 1, 5000, 5}
	tiny := row{1, 6000, .030, .036, 3, 5}
	unused := row{0, 6000, 20, 14, 300, 300}
	heavy := row{1, 7200000, .012, .017, 3, 5}
	mild := row{0, 200, 100, 80, 900, 700}
	short := 1.0 / 6
	fk := PurposeForeignKey
	cases := []struct {
		look   IndexLook
		reason string
		net    float64
	}{
		{decisionInput(2, 12000, "", fast), ReasonHelped, 2994000},
		{decisionInput(2, 12000, "", fast, tiny), ReasonHelped, 2993964},
		{decisionInput(2, 12000, "", fast, row{2, 6000, .05, .06, 4, 4}), ReasonHelped, 2994000},
		{decisionInput(24, 144000, "", row{0, 6000, 100, 88, 900, 800}), ReasonHelped, 72000},
		{decisionInput(2, 12000, "", row{0, 6000, 15, .5, 300, 4}, row{2, 6000, 85, 85, 9000, 9000}), ReasonHelped, 87000},
		{decisionInput(72, 0, "", row{0, 6000, 17.1, 10, 300, 300}), ReasonNotUsed, 42600},
		{decisionInput(72, 0, "", unused), ReasonNotUsed, 36000},
		{decisionInput(2, 8334, "", row{0, 4167, 9, .06, 1200, 9}), ReasonHelped, 37253},
		{decisionInput(24, 4800, "", mild, heavy), ReasonHurt, -32000},
		{decisionInput(2, 400, "", row{0, 200, 100, 20, 900, 100}, row{2, 10, 900, 9000, 9000, 40000}), ReasonHurt, -65000},
		{decisionInput(72, 432000, "", row{0, 6000, 100, 96, 900, 880}), ReasonNoClearEffect, 24000},
		{decisionInput(72, 432000, "", row{0, 6000, 500, 600, 5000, 5}), ReasonNoClearEffect, 0},
		{decisionInput(short, 1000, "", row{0, 6000, 100, 130, 900, 2000}), ReasonHurt, -180000},
		{decisionInput(72, 3, "", row{0, 1.0 / 24, 4000, 20, 90000, 9}), ReasonNotMeasurable, 0},
		{decisionInput(72, 0, fk, tiny), ReasonNotMeasurable, -36},
		{decisionInput(72, -1, "", unused), ReasonNotMeasurable, 36000},
		{decisionInput(72, 432000, "", row{0, 6000, 100, 88, 900, 890}), ReasonNoClearEffect, 72000},
		{decisionInput(short, 0, fk, row{1, 7200000, .012, .022, 3, 5}), ReasonHurt, -72000},
		{decisionInput(72, 14400, "", mild, row{0, 10.0 / 24, 60000, 100, 90000, 9},
			row{1, 1000000, .03, .04, 3, 5}), ReasonHelped, 18958},
		{decisionInput(72, 0, "", unused), ReasonNotUsed, 36000},
	}
	cases[2].look.Stmts[1].UsesIndex = false
	cases[19].look.Stmts[0].UsesIndex = true
	for i, c := range cases {
		d := DecideIndex(c.look)
		if d.Reason != c.reason || math.Abs(d.Net()-c.net) > .51 {
			t.Errorf("case %d: %+v, want %s with net %v", i+1, d, c.reason, c.net)
		}
	}
}

func TestIndexDecisionSafeBoundaries(t *testing.T) {
	l := decisionInput(72, 0, "", [6]float64{0, 6000, 20, 14, 300, 300})
	l.ReplicaUseUnknown = true
	if d := DecideIndex(l); d.Do != DoKeep || d.Reason != ReasonNotMeasurable {
		t.Fatalf("unknown: %+v", d)
	}
	l.ReplicaUseUnknown = false
	w := WatchState{Window: 72 * time.Hour, Criterion: Criterion{HardMax: 72 * time.Hour}}
	v := indexVerdict(w, l)
	if v.Outcome != OutcomeNeutral || !v.Retain || v.Revert || v.Reason != ReasonNotUsed {
		t.Fatalf("automatic rollback or credit without evidence: %+v", v)
	}
	l.Valid = false
	if d := DecideIndex(l); d.Do != DoUndo || d.Reason != ReasonInvalid {
		t.Errorf("invalid: %+v", d)
	}
	l.Valid = true
	l.Hours = math.NaN()
	if d := DecideIndex(l); d.Do != DoKeep || d.Reason != ReasonNotMeasurable {
		t.Errorf("NaN: %+v", d)
	}
	l.Hours = 72
	l.Age = 1
	l.Stmts[0].After.SEMs = 1e6
	if d := DecideIndex(l); d.Do != DoWait {
		t.Errorf("noise: %+v", d)
	}
}

func TestWatchSampleUsesBucketMeans(t *testing.T) {
	x := indexSample([]Bucket{{Calls: 10, TotalMs: 20, Blocks: 80}, {Calls: 30, TotalMs: 20, Blocks: 20}})
	if x.Calls != 40 || x.Buckets != 2 || x.MeanMs != 1 || x.BlocksPerCall != 2.5 || x.SEMs <= 0 {
		t.Fatalf("bad aggregation: %+v", x)
	}
	if z := indexSample(nil); z != (IndexSample{}) {
		t.Errorf("empty: %+v", z)
	}
}
