package querystore

import (
	"strings"
	"testing"
	"time"
)

func TestTopRecentCostFromMeasuredPairs(t *testing.T) {
	pool, ctx := requireDB(t)
	defer pool.Close()
	first := time.Date(2020, 3, 19, 7, 0, 0, 0, time.UTC)
	const id = 7_409_141_041
	req := topWindow(t, ctx, pool, first, id, id+3)
	req.To = first.Add(4 * time.Minute)
	for n := 0; n < 5; n++ {
		at := first.Add(time.Duration(n) * time.Minute)
		for k := int64(0); k < 4; k++ {
			total := float64(n * 100)
			epoch := first
			rows := int64(n * 10)
			if n == 4 && k != 1 {
				total = 5300
			}
			if n == 3 && k == 2 {
				epoch = at
			}
			if n == 4 && k == 3 {
				rows = 5
			}
			seedTop(t, ctx, pool, []topSeed{{qid: id + k, at: at, calls: int64(n * 10),
				total: total, rows: rows, epoch: &epoch}})
		}
	}
	res, err := Top(ctx, pool, req)
	if err != nil || len(res.Queries) != 4 {
		t.Fatalf("window %+v, error %v", res, err)
	}
	firstRow := res.Queries[0]
	if firstRow.QueryID != id || firstRow.Calls != 40 || firstRow.TotalMs != 5300 ||
		firstRow.Intervals != 4 || firstRow.MeanMs() != 132.5 {
		t.Fatalf("ranking or aggregate changed: %+v", firstRow)
	}
	hint := firstRow.RecentSlowdown
	if hint == nil || hint.Calls != 10 || hint.PriorCalls != 30 ||
		hint.MeanMs != 500 || hint.BaselineMs != 10 {
		t.Fatalf("wanted 10 at 500 vs 30 at 10, got %+v", hint)
	}
	for _, row := range res.Queries[1:] {
		if row.RecentSlowdown != nil {
			t.Fatalf("warning for quiet or reset row %+v", row)
		}
	}
	assertQuietWindow(t, req, func(r TopRequest) (TopResult, error) { return Top(ctx, pool, r) })
	seedTop(t, ctx, pool, []topSeed{{qid: id, at: req.To.Add(time.Minute), calls: 50,
		total: 5400, rows: 50, epoch: &first}})
	req.To = req.To.Add(time.Minute)
	res, err = Top(ctx, pool, req)
	if err != nil || len(res.Queries) != 4 || res.Queries[0].RecentSlowdown != nil ||
		res.Queries[0].Calls != 50 {
		t.Fatalf("recovered window %+v, error %v", res, err)
	}
}

func assertQuietWindow(t *testing.T, req TopRequest, read func(TopRequest) (TopResult, error)) {
	t.Helper()
	req.To = req.To.Add(151 * time.Second)
	res, err := read(req)
	if err != nil || len(res.Queries) != 4 || res.Queries[0].RecentSlowdown != nil {
		t.Fatalf("stale window %+v, error %v", res, err)
	}
}

func TestTopRecentCostReadFailure(t *testing.T) {
	pool, ctx := requireDB(t)
	pool.Close()
	req := TopRequest{From: time.Unix(1, 0), To: time.Unix(2, 0), Order: OrderCalls, Limit: 1}
	res, err := Top(ctx, pool, req)
	if err == nil || !strings.Contains(err.Error(), "top queries") || len(res.Queries) != 0 {
		t.Fatalf("read failure leaked results: %+v %v", res, err)
	}
}
