package api

import (
	"net/http"
	"testing"
)

func TestPlanOutcomesFilterRejectsAmbiguity(t *testing.T) {
	h := outcomesMux(offlineFleet("orders"), nil)
	for _, q := range []string{"plan_id=1", "database=orders&plan_id=-1", "database=orders&plan_id=",
		"database=orders&plan_id=0", "database=orders&plan_id=1&plan_id=2",
		"database=orders&plan_id=malformed"} {
		code, _, body := inboxGet(t, h, "/api/v1/outcomes?"+q, testViewerUser())
		if code != http.StatusBadRequest {
			t.Errorf("%s returned %d %s", q, code, body)
		}
	}
}
