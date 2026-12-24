package evidence

import (
	"encoding/json"
	"strings"
	"testing"
)

// Pure projection with no shared state. The coordinator covers PostgreSQL,
// revision replay, lock transitions and the separate proposal boundary.
func TestPlannerProjectionKeepsIncompleteEstimatesOutOfAdvice(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"validated":false}`, `{"validated":true}`,
		`{"verdict":"unverified","planned":1,"missed":2,"pct":57.6,"size":2048}`,
		`{"verdict":"unverified","planned":1,"missed":1,"pct":-25}`,
	} {
		got := readPlanner([]byte(raw))
		b, err := json.Marshal(got)
		if got == nil || err != nil || got.State != "unverified" ||
			strings.Contains(string(b), "cost_reduction") || strings.Contains(string(b), "size") {
			t.Errorf("unverified study %s -> %s, %v", raw, b, err)
		}
		if strings.Contains(raw, "2048") && (got.Planned != 1 || got.Missed != 2) {
			t.Errorf("lost partial counts %+v", got)
		}
	}
}

func TestPlannerProjectionRequiresCompleteSupport(t *testing.T) {
	valid := `{"verdict":"verified","validated":true,"planned":1,"missed":0,"pct":100,"size":1}`
	p := readPlanner([]byte(valid))
	if p == nil || p.State != "verified" || p.Planned != 1 || p.CostReductionPct != 100 ||
		p.SizeBytes != "1" {
		t.Fatalf("valid %+v", p)
	}
	for _, raw := range []string{
		"", "null", "[]", "{", `{"verdict":"rejected"}`, `{"verdict":"other"}`,
		`{"verdict":"unverified","validated":true}`, `{"planned":-1}`,
		`{"planned":2147483648}`, `{"missed":-1}`, `{"missed":0.5}`,
		`{"validated":null}`, `{"verdict":""}`, `{"verdict":null}`,
		`{"validated":"yes"}`, `{"size":-1}`, `{"verdict":"verified","validated":true}`,
		strings.Replace(valid, "100", "101", 1),
		strings.Replace(valid, "100", "-1", 1),
		strings.Replace(valid, "true", "false", 1),
		strings.Replace(valid, `"planned":1`, `"planned":0`, 1),
		strings.Replace(valid, `"size":1`, `"size":0`, 1),
		strings.Replace(valid, `"missed":0`, `"missed":1`, 1),
	} {
		if p := readPlanner([]byte(raw)); p != nil {
			t.Errorf("accepted invalid study %s as %+v", raw, p)
		}
	}
}
