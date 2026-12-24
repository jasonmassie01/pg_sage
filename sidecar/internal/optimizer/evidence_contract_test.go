package optimizer

import (
	"math"
	"slices"
	"testing"
)

// Inputs are pure SQL and cost records without shared references. Session
// behavior, cancellation and permission checks belong in the live fixture.
func TestSearchPart(t *testing.T) {
	for _, tc := range []struct{ in, out string }{
		{"", ""},
		{"INSERT INTO j SELECT * FROM t", ""},
		{"UPDATE j SET s = $1", ""},
		{"MERGE INTO j", ""},
		{"DELETE FROM j WHERE CURRENT OF c", ""},
		{"SELECT a FROM j;DELETE FROM j", ""},
		{"UPDATE t SET note = 'where' WHERE ref = $2 OR k = $2 RETURNING id",
			"SELECT t.ctid FROM t WHERE ref = $1 OR k = $1"},
		{"DELETE FROM a USING b WHERE a.id = b.id AND b.day < $1",
			"SELECT a.ctid FROM a, b WHERE a.id = b.id AND b.day < $1"},
		{"UPDATE ONLY app.jobs AS j SET a=$1 FROM b WHERE j.id=b.id AND x=$2",
			"SELECT j.ctid FROM ONLY app.jobs AS j, b WHERE j.id=b.id AND x=$1"},
		{"SELECT id FROM j WHERE s=$1 LIMIT $2 FOR UPDATE SKIP LOCKED",
			"SELECT id FROM j WHERE s=$1 LIMIT $2"},
		{`UPDATE "Order" SET "From"=$1 /* WHERE */ WHERE "x"=$2`,
			`SELECT "Order".ctid FROM "Order" WHERE "x"=$1`},
	} {
		got, ok := SearchPart(tc.in)
		if (tc.out != "") != ok || got != tc.out {
			t.Errorf("%q got %q,%v", tc.in, got, ok)
		}
	}
}

func TestFingerprintIncludesRealColumns(t *testing.T) {
	if FingerprintQuery("select min(a) from t") == FingerprintQuery("select min(b) from t") {
		t.Error("different aggregate arguments grouped")
	}
	grouped := GroupByFingerprint([]QueryInfo{
		{QueryID: 1, Text: "select * from t where x in ($1,$2)", Calls: 3},
		{QueryID: 2, Text: "select * from t where x in ($1,$2,$3)", Calls: 8},
	})
	if len(grouped) != 1 || !slices.Equal(grouped[0].QueryIDs, []int64{1, 2}) ||
		grouped[0].Calls != 11 {
		t.Fatalf("groups %#v", grouped)
	}
}

func TestConstantFrequency(t *testing.T) {
	stats := []ColStat{{Column: "status", MostCommonVals: []string{"done", "open"},
		MostCommonFreqs: []float64{.60, .02}}}
	for _, q := range []string{"status=$1", "status='done'", "status='unseen'"} {
		if got := DetectPartialCandidates([]QueryInfo{{Text: "select * from t where " + q}},
			stats); len(got) != 0 {
			t.Errorf("unsupported %s => %v", q, got)
		}
	}
	got := DetectPartialCandidates([]QueryInfo{{Text: "select * from t where status='open'"}}, stats)
	if len(got) != 1 || got[0].Selectivity != .02 {
		t.Fatalf("frequency %v", got)
	}
}

func TestShapeKeepsSemanticCasts(t *testing.T) {
	const a = "CREATE INDEX i ON public.t "
	if CoveredBy(a+"((ts::date))", a+"(ts)") ||
		CoveredBy(a+"((id::text))", a+"(id)") {
		t.Error("cast disappeared")
	}
	if Subsumes(a+"(id) WHERE tag='ok'", a+"(id) WHERE tag='OK' AND hidden") {
		t.Error("quoted value case disappeared")
	}
}

func TestIndexReadEstimate(t *testing.T) {
	for _, tc := range []struct{ distinct, cost, want float64 }{
		{20000, 4, .95}, {100, 4, 0}, {5, 4, 0}, {100, 1.1, .69},
		{math.NaN(), 4, 0}, {100, -1, 0},
	} {
		c := plannerCosts{randomPage: tc.cost, tuple: .01, indexTuple: .005}
		f := estimateGain(393261, 5000, 1/tc.distinct, 9916, 9916, c)
		if math.IsNaN(f) || math.Abs(f-tc.want) > .01 {
			t.Errorf("estimate %+v => %v", tc, f)
		}
	}
}
