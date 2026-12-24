package api

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// All writes target fresh DBs. Concurrent tabs, missing users and storage failures
// have their own route coverage in review_view_db_test.go.
func TestReviewGradeDBExactIDsThroughReceipt(t *testing.T) {
	p := auditPool(t, "review_grade_exact")
	h := reviewMux(t, p)
	ids := []int64{1<<53 - 1, 1 << 53, 1<<53 + 1, math.MaxInt64}
	for i, id := range ids {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			_, err := p.Exec(t.Context(),
				"SELECT setval(pg_get_serial_sequence('sage.review_run','id'),$1,false)", id)
			if err != nil {
				t.Fatal(err)
			}
			if got := seededRunID(t, rubric.NewStore(p)); got != id {
				t.Fatalf("fixture id %d, want %d", got, id)
			}
			var previous int64
			if i > 0 {
				previous = ids[i-1]
			}
			assertGradeAndReportID(t, h, id, previous)
			for _, first := range []bool{true, false} {
				assertExactView(t, h, id, first)
			}
			var n int
			err = p.QueryRow(t.Context(), `SELECT count(*) FROM sage.review_view
				WHERE run_id=$1 AND user_id=$2`, id, testViewerUser().ID).Scan(&n)
			if err != nil || n != 1 {
				t.Fatalf("run %d receipt count = %d, %v", id, n, err)
			}
		})
	}
}

func assertGradeAndReportID(t *testing.T, h http.Handler, id, previous int64) {
	t.Helper()
	code, body := drillGet(t, h, "/api/v1/databases/orders/review/grade")
	var grade struct {
		Latest       rubric.Run `json:"latest"`
		Previous     rubric.Run `json:"previous"`
		PreviousText *string    `json:"previous_id_text"`
		Text         *string    `json:"latest_id_text"`
		ViewedAt     *string    `json:"viewed_at"`
		Report       struct {
			RunID int64   `json:"run_id"`
			Text  *string `json:"run_id_text"`
		} `json:"report"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &grade) != nil ||
		grade.Latest.Database != "orders" || grade.Latest.ID != id || grade.Report.RunID != id ||
		grade.ViewedAt != nil || grade.Previous.ID != previous {
		t.Fatalf("run %d grade status %d, unexpected identity or premature receipt", id, code)
	}
	expectWireID(t, previous, grade.PreviousText)
	expectWireID(t, id, grade.Text)
	expectWireID(t, id, grade.Report.Text)
}

func assertExactView(t *testing.T, h http.Handler, id int64, first bool) {
	t.Helper()
	code, body := postViewed(t, h, viewedPath(id), testViewerUser())
	var receipt struct {
		viewedBody
		Text *string `json:"run_id_text"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &receipt) != nil ||
		receipt.RunID != id || receipt.First != first || receipt.ViewedAt.IsZero() {
		t.Fatalf("run %d receipt first=%t status %d, got %+v", id, first, code, receipt)
	}
	expectWireID(t, id, receipt.Text)
	if got := getReviewPage(t, h).ViewedAt; got == nil || !got.Equal(receipt.ViewedAt) {
		t.Fatalf("reloading grade %d gave %v, want %v", id, got, receipt.ViewedAt)
	}
}

func expectWireID(t *testing.T, id int64, text *string) {
	t.Helper()
	if id <= 1<<53-1 {
		if text != nil {
			t.Fatalf("safe ID %d has redundant companion %q", id, *text)
		}
	} else if text == nil || *text != strconv.FormatInt(id, 10) {
		t.Fatalf("exact decimal companion missing or incorrect for %d", id)
	}
}

func TestReviewGradeDBRejectsAliasedIDsWithoutEffects(t *testing.T) {
	p := auditPool(t, "review_grade_alias")
	h := reviewMux(t, p)
	id := seedInvestigation(t, p)
	key := strconv.FormatInt(id, 10)
	for _, alias := range []string{"0" + key, "+" + key, "-1", "0", "9223372036854775808"} {
		base := "/api/v1/databases/orders/review/runs/" + alias + "/"
		for _, action := range []string{"viewed", "resume", "pause", "cancel"} {
			code, _ := gatePost(t, h, base+action, testAdminUser())
			if code != http.StatusBadRequest {
				t.Errorf("%s %s status %d, want 400", action, alias, code)
			}
		}
	}
	checkInvestigation(t, p, id, "waiting_observation", "waiting", false)
	var n int
	err := p.QueryRow(t.Context(), "SELECT count(*) FROM sage.review_view").Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("aliased requests created %d receipts: %v", n, err)
	}
}
