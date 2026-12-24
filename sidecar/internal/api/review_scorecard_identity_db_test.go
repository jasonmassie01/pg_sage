package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/review/modelgate"
	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

// Read the same data as both roles. A scorecard is read-only even for an admin.
// Simultaneous approvals and lost grants are covered by the gate's transaction tests.
type scorecardProof struct {
	Gate               []modelgate.Row `json:"gate"`
	PendingUnavailable bool            `json:"pending_unavailable"`
	Scorecard          struct {
		Database  string `json:"database"`
		Reviews   int    `json:"reviews"`
		PerReview []struct {
			Run struct {
				ID       int64   `json:"id"`
				Exact    *string `json:"id_text"`
				Database string  `json:"database"`
			} `json:"run"`
		} `json:"per_review"`
	} `json:"scorecard"`
}

func getScorecardProof(t *testing.T, h http.Handler, user *auth.User) scorecardProof {
	t.Helper()
	w := httptest.NewRecorder()
	const path = "/api/v1/databases/orders/review/scorecard"
	h.ServeHTTP(w, withUser(httptest.NewRequest(http.MethodGet, path, nil), user))
	var got scorecardProof
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
		got.Scorecard.Database != "orders" || got.Gate == nil || got.Scorecard.PerReview == nil ||
		len(got.Scorecard.PerReview) != got.Scorecard.Reviews {
		t.Fatalf("scorecard read by %s had status %d or missing scope/counts", user.Role, w.Code)
	}
	return got
}

func TestReviewScorecardDBEmptyAndUnqualified(t *testing.T) {
	p := auditPool(t, "scorecard_empty_gate")
	h := gateMux(t, p)
	g := modelgate.New(p, "orders", modelgate.Options{Thresholds: modelgate.DefaultThresholds()})
	for _, user := range []*auth.User{testViewerUser(), testAdminUser()} {
		got := getScorecardProof(t, h, user)
		if got.Scorecard.Reviews != 0 || len(got.Gate) != 0 || got.PendingUnavailable {
			t.Fatalf("empty read fabricated evidence for %s", user.Role)
		}
	}
	if _, err := g.Evaluate(t.Context(), "local", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, user := range []*auth.User{testViewerUser(), testAdminUser()} {
		got := getScorecardProof(t, h, user)
		if got.Scorecard.Reviews != 0 || len(got.Gate) != 2 || got.PendingUnavailable ||
			got.Gate[0].Verdict != modelgate.StateNotEligible ||
			got.Gate[1].Verdict != modelgate.StateModelOn {
			t.Fatalf("bad advisory shape for %s: %+v", user.Role, got.Gate)
		}
		for _, row := range got.Gate {
			if row.Scope.Database != "" || row.Scope.Actions != nil ||
				row.Evidence.Model != "local" || row.Model != "local" || row.Reason == "" {
				t.Fatalf("unqualified scope = %+v for %s", row, user.Role)
			}
		}
	}
}

func TestReviewScorecardDBAdjacentBigintReviews(t *testing.T) {
	p := auditPool(t, "scorecard_adjacent")
	_, err := p.Exec(t.Context(),
		"SELECT setval(pg_get_serial_sequence('sage.review_run','id'),$1,false)", int64(1<<53-1))
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1<<53 - 1); i <= 1<<53+1; i++ {
		run, err := reviewtest.SeedReview(t.Context(), p, reviewtest.Review{Database: "orders"})
		if err != nil || run != i {
			t.Fatalf("wanted run %d, got %d, %v", i, run, err)
		}
	}
	got := getScorecardProof(t, gateMux(t, p), testViewerUser())
	if got.Scorecard.Reviews != 3 {
		t.Fatalf("review count = %d", got.Scorecard.Reviews)
	}
	for i, row := range got.Scorecard.PerReview {
		want := 1<<53 + 1 - int64(i)
		if row.Run.Database != "orders" || row.Run.ID != want {
			t.Fatalf("review %d = %+v, want orders %d", i, row.Run, want)
		}
		expectWireID(t, want, row.Run.Exact)
	}
}

func TestReviewScorecardDBPendingMatchesLiveWindow(t *testing.T) {
	p := auditPool(t, "scorecard_expired_gate")
	h := gateMux(t, p)
	id := seedGatePass(t, p)
	path := "/api/v1/databases/orders/review/gate/0" + strconv.FormatInt(id, 10) + "/approve"
	if status, _ := gatePost(t, h, path, testAdminUser()); status != http.StatusBadRequest {
		t.Fatalf("aliased gate identity returned %d, want 400", status)
	}
	for _, offset := range []int{0, -3600, 600, -300} {
		res, err := p.Exec(t.Context(), `UPDATE sage.review_gate
			SET evaluated_at = clock_timestamp() + make_interval(secs => $1)
			WHERE id = $2`, offset, id)
		if err != nil || res.RowsAffected() != 1 {
			t.Fatalf("moving the pending evaluation: %v", err)
		}
		for _, user := range []*auth.User{testViewerUser(), testAdminUser()} {
			got := getScorecardProof(t, h, user)
			if got.Scorecard.Reviews != 50 || len(got.Gate) != 2 || got.Gate[0].ID != id ||
				got.Gate[0].Verdict != modelgate.StatePending || got.Gate[0].ApprovedAt != nil ||
				got.PendingUnavailable != (offset > 0 || offset <= -3600) {
				t.Fatalf("offset %d (%s) pending unavailable=%v", offset, user.Role,
					got.PendingUnavailable)
			}
		}
	}
}

func TestReviewScorecardDBSettingsChangeHidesPendingGrant(t *testing.T) {
	p := auditPool(t, "scorecard_changed_gate")
	h := gateMux(t, p)
	id := seedGatePass(t, p)
	// A prior evaluation used a different minimum. It remains history even if
	// the database clock and qualification scope still match the Inbox window.
	res, err := p.Exec(t.Context(), `UPDATE sage.review_gate
		SET evidence = jsonb_set(evidence, '{thresholds,min_reviews}', '49'::jsonb)
		WHERE id=$1`, id)
	if err != nil || res.RowsAffected() != 1 {
		t.Fatalf("historical settings: %v", err)
	}
	path := "/api/v1/databases/orders/review/gate/" + strconv.FormatInt(id, 10) + "/approve"
	for _, user := range []*auth.User{testViewerUser(), testAdminUser()} {
		got := getScorecardProof(t, h, user)
		if !got.PendingUnavailable || len(got.Gate) != 2 || got.Gate[0].ID != id ||
			got.Gate[0].Thresholds.MinReviews != 49 || got.Gate[0].ApprovedAt != nil {
			t.Fatalf("historical approval available or hidden from history for %s", user.Role)
		}
		want := http.StatusForbidden
		if user.Role == testAdminUser().Role {
			want = http.StatusConflict
		}
		if code, _ := gatePost(t, h, path, user); code != want {
			t.Fatalf("old settings posted by %s returned %d, want %d", user.Role, code, want)
		}
	}
	after := getScorecardProof(t, h, testViewerUser())
	if len(after.Gate) != 2 || after.Gate[0].ID != id || after.Gate[0].ApprovedAt != nil ||
		after.Gate[0].Verdict != modelgate.StatePending {
		t.Fatal("a stale evaluation granted authority or changed the gate")
	}
}
