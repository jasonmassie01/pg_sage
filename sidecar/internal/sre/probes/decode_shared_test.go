package probes

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

// Pure decoders consume immutable probe results. No shared state or server.
func TestDecodedShiftsKeepSignedBounds(t *testing.T) {
	t.Parallel()
	res := okResult(PlanRegressions, nil,
		Row{"queryid": float64(math.MinInt64)},
		Row{"queryid": 0},
		Row{"queryid": json.Number("9223372036854775807")},
		Row{"queryid": math.Nextafter(0x1p63, 0)})
	rows, err := PlanShifts(res)
	if err != nil || len(rows) != 4 {
		t.Fatalf("decoded %d rows: %v", len(rows), err)
	}
	for i, want := range []int64{math.MinInt64, 0, math.MaxInt64, math.MaxInt64 - 1023} {
		if rows[i].QueryID != want || !math.IsNaN(rows[i].AfterMeanMS) {
			t.Errorf("row %d: got %+v, want query %d with unknown mean", i+1, rows[i], want)
		}
	}
}

func TestDecodedShiftsDiscardPartialResults(t *testing.T) {
	t.Parallel()
	for _, bad := range []any{nil, "1", 1.2, math.NaN(), math.Inf(1), math.Inf(-1),
		math.Nextafter(-0x1p63, math.Inf(-1)), float64(0x1p63), json.Number("9223372036854775808")} {
		res := okResult(PlanRegressions, nil, Row{"queryid": 41}, Row{"queryid": bad})
		got, err := PlanShifts(res)
		if got != nil || err == nil ||
			!strings.HasPrefix(err.Error(), "plan_regressions row 2: queryid ") {
			t.Errorf("bad ID %v returned rows %v, error %v", bad, got, err)
		}
	}
}

func TestDecodedListsPreserveStatus(t *testing.T) {
	t.Parallel()
	res := okResult(TempFileHolders, nil)
	if rows, err := TempHolders(res); rows != nil || err != nil {
		t.Fatalf("empty result: %+v, %v", rows, err)
	}
	res.Rows = []Row{{"pid": 17, "query_id": math.Inf(1)}}
	res.Status = StatusUnsupported
	var unavailable *UnavailableError
	if rows, err := TempHolders(res); rows != nil || !errors.As(err, &unavailable) ||
		unavailable.ProbeID != TempFileHolders || unavailable.Status != StatusUnsupported {
		t.Fatalf("unsupported result: %+v, %v", rows, err)
	}
	res.Status = StatusOK
	rows, err := TempHolders(res)
	if err != nil || len(rows) != 1 || rows[0].PID != 17 || rows[0].QueryIDKnown {
		t.Fatalf("invalid optional query ID: %+v, %v", rows, err)
	}
	if other, err := LongXacts(res); other != nil || err == nil ||
		!strings.Contains(err.Error(), "is not long_transactions") {
		t.Errorf("wrong probe accepted: %+v, %v", other, err)
	}
}
