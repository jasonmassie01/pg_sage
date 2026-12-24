//go:build !cgo

package coordinator

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/sqlast"
)

// No parser is available. The refusal precedes any reading or ownership check.
func TestReviewHistoryRequiresParser(t *testing.T) {
	q, err := parseHistorySQL("SELECT calls FROM review_hourly")
	if !errors.Is(err, sqlast.ErrUnavailable) || q.canonical != "" {
		t.Fatalf("unverified query %+v: %v", q, err)
	}
}
