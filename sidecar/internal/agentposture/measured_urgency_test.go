package agentposture

import (
	"github.com/pg-sage/sidecar/internal/pgversion"
	"testing"
	"time"
)

// Pure projection. Detecting these facts is covered with real databases.
func TestSupportAndExposurePriorityNeedKnownFacts(t *testing.T) {
	date, _ := pgversion.EOLDate(16)
	end, err := time.Parse(time.DateOnly, date)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := eolFinding(160000, end.Add(-91*24*time.Hour)); ok {
		t.Fatal("alerted outside the support window")
	}
	f, ok := eolFinding(160000, end.Add(-90*24*time.Hour))
	d := f.AnalyzerFinding().Detail
	if !ok || d["urgency"] != "plan" || d["due_at"] != end.Format(time.RFC3339) {
		t.Fatal(d)
	}
	f, ok = eolFinding(160000, end)
	if !ok || f.AnalyzerFinding().Detail["horizon"] != "this month" {
		t.Fatal(f)
	}
	for _, tc := range []struct {
		observed string
		want     any
	}{
		{DataAPIExposed, "now"}, {DataAPINotExposed, "plan"}, {DataAPIUnknown, nil}, {"", nil},
	} {
		src := Finding{Detector: "AP-03", Severity: Critical, DataAPIExposed: tc.observed,
			anonymousRead: true}
		row := src.AnalyzerFinding()
		if row.Detail["urgency"] != tc.want || row.RecommendedSQL != "" {
			t.Fatalf("state %s: %+v", tc.observed, row)
		}
	}
}

func TestAnonymousReadRequiresMatchingPrivilege(t *testing.T) {
	reach := []Role{{OID: 9, Name: "anon"}, {OID: 12, Name: "authenticated"}}
	for _, tc := range []struct {
		grant string
		want  bool
	}{
		{"0:SELECT", true}, {"9:SELECT", true}, {"12:SELECT", false},
		{"9:UPDATE", false}, {"bad:SELECT", false}, {"", false},
	} {
		if got := canReadAnonymously(Env{}, reach, []string{tc.grant}); got != tc.want {
			t.Errorf("%q gives %v", tc.grant, got)
		}
	}
}
