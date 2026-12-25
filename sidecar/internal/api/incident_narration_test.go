package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIncidentDetailNarration(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	db := phase2TempIncidentDB(t, ctx, pool, "narration")
	id := "99999999-9999-4999-8999-999999999991"
	seedIncidentWithID(t, ctx, db.pool, id, db.name)
	const narrative = `{"source":"llm","text":"The queue is growing.","citations":["E1"]}`
	if _, err := db.pool.Exec(ctx, `UPDATE sage.incidents SET narration=$2::jsonb
		WHERE id=$1`, id, narrative); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/incidents/"+id+"?database=lifecycle", nil)
	req.SetPathValue("id", id)
	res := httptest.NewRecorder()
	incidentDetailHandler(singleIncidentManager(db)).ServeHTTP(res, req)
	var body struct {
		Narration struct {
			Source, Text string
			Citations    []string
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	n := body.Narration
	if res.Code != http.StatusOK || n.Source != "llm" || n.Text != "The queue is growing." ||
		len(n.Citations) != 1 || n.Citations[0] != "E1" {
		t.Fatalf("incident details = %d %+v", res.Code, n)
	}
}
