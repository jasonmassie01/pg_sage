package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/trigger"
)

// Check the public payload of an active investigation after a newer ordinary grade.
func TestReviewTriggerFollowsInvestigation(t *testing.T) {
	p := auditPool(t, "trigger_identity")
	id := seedInvestigation(t, p)
	ts := trigger.NewStore(p)
	ctx := t.Context()
	for _, db := range []string{"orders", "other"} {
		at := time.Now().UTC()
		tid, fired, err := ts.Fire(ctx, trigger.Trigger{Database: db, FiredAt: at,
			Key: "migration:" + db, Kind: trigger.KindLargeMigration,
			Detail: map[string]any{"tables": []string{db}}})
		if err != nil || !fired {
			t.Fatalf("fire %v: %v", fired, err)
		}
		ids := []int64{tid}
		if _, err = ts.Claim(ctx, db, ids, "owner", at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err = ts.Consume(ctx, ids, id); err != nil {
			t.Fatal(err)
		}
	}
	h := reviewMux(t, p)
	code, body := drillGet(t, h, "/api/v1/databases/orders/review/grade")
	var gr reviewGradeResponse
	if code != 200 || json.Unmarshal(body, &gr) != nil || gr.Latest == nil || gr.Latest.ID == id ||
		gr.Investigation == nil || len(gr.WhyNow) != 0 {
		t.Fatalf("grade response %d %s", code, body)
	}
	code, body = drillGet(t, h, fmt.Sprintf("%s%d", runPath, id))
	var record reviewRecord
	if code != 200 || json.Unmarshal(body, &record) != nil {
		t.Fatalf("record %d %s", code, body)
	}
	for _, r := range []*reviewRecord{&record, gr.Investigation} {
		if r.View == nil || r.RunID != id || len(r.WhyNow) != 1 || r.WhyNow[0].Database != "orders" ||
			r.WhyNow[0].RunID != id || r.WhyNow[0].Kind != trigger.KindLargeMigration {
			t.Fatalf("wrong trigger association: %+v", r)
		}
	}
}

func TestReviewOperatorHoldPermissions(t *testing.T) {
	p := auditPool(t, "review_hold")
	id := seedInvestigation(t, p)
	h := reviewMux(t, p)
	path := fmt.Sprintf("%s%d/", runPath, id)
	if code, _ := gatePost(t, h, path+"pause", testOperatorUser()); code != http.StatusForbidden {
		t.Fatalf("operator hold: %d", code)
	}
	for _, step := range []struct {
		action string
		code   int
		want   string
	}{
		{"pause", 200, "waiting_operator"}, {"pause", 409, "waiting_operator"},
		{"resume", 200, "queued"}, {"cancel", 200, "cancelled"}, {"pause", 409, "cancelled"},
	} {
		code, _ := gatePost(t, h, path+step.action, testAdminUser())
		var state string
		var calls int
		err := p.QueryRow(t.Context(), `SELECT state,remaining_calls
   FROM sage.review_investigation WHERE run_id=$1`, id).Scan(&state, &calls)
		if err != nil || code != step.code || state != step.want || calls != 2 {
			t.Fatalf("%s: HTTP %d, state %s, calls %d, err %v", step.action, code, state, calls, err)
		}
	}
}
