//go:build cgo

package broker

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard/classify"
	"github.com/pg-sage/sidecar/internal/agentguard/decide"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
)

// The real fixture exercises the classifier and PostgreSQL's reported column origins.
// No concurrent access here. Classification and connection state belong to one call.
func TestReadPublicAggregatesOnMixedRelation(t *testing.T) {
	f := newFixture(t, envbind.EnvProd)
	f.classifyColumn(t, "people", "ssn", classify.ClassPII)
	for sql, want := range map[string]string{
		"SELECT count(*) FROM people":                            "2",
		"SELECT count(id) FROM people":                           "2",
		"SELECT id % 2 FROM people ORDER BY id":                  "1",
		"SELECT 42 FROM people LIMIT 1":                          "42",
		"SELECT max(id) FROM (SELECT * FROM people) p":           "2",
		"WITH p AS (SELECT * FROM people) SELECT max(id) FROM p": "2",
		"SELECT count(*) FROM people_view":                       "2",
		"SELECT count(*) FROM people p JOIN people q USING(id)":  "2",
	} {
		r := f.query(t, sql)
		if r.Status != StatusOK || cell(t, r, 0, 0) != want || len(r.Masked) != 0 {
			t.Errorf("%s expected %s, got %+v", sql, want, r)
		}
	}
}

func TestReadMixedRelationRequiresProvenFields(t *testing.T) {
	f := newFixture(t, envbind.EnvProd)
	f.classifyColumn(t, "people", "ssn", classify.ClassPII)
	for _, sql := range []string{
		"SELECT count(*) FROM people p JOIN people q USING(ssn)",
		"SELECT count(*) FROM people p NATURAL JOIN people q",
		"SELECT id FROM people AS p(ssn,id)",
		"SELECT p FROM people p",
		"SELECT max(ssn) FROM people",
		"SELECT count(ssn) FROM people",
		"SELECT length(ssn) FROM people",
		"SELECT count(ssn) FROM people_view",
		"WITH p AS (SELECT * FROM people) SELECT max(ssn) FROM p",
		"SELECT max(ssn) FROM (SELECT * FROM people) p",
	} {
		r := f.query(t, sql)
		if r.Verdict != VerdictBlocked || r.ReasonCode != string(decide.ReasonClassification) ||
			len(r.Rows) != 0 {
			t.Errorf("%s returned %+v", sql, r)
		}
	}
}
