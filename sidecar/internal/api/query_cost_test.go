package api

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/querystore"
)

func TestRecentTopChangeProjection(t *testing.T) {
	hint := &querystore.RecentSlowdown{Calls: 6, PriorCalls: 26, MeanMs: 1400, BaselineMs: 35}
	res := querystore.TopResult{Queries: []querystore.WindowStat{
		{QueryID: 9007199254740993, Calls: 32, TotalMs: 9310, RecentSlowdown: hint},
		{QueryID: 9007199254740994, Calls: 80, TotalMs: 900},
	}}
	rows, _, _ := mergeTopTexts("dispatch", res, nil, nil, 10)
	if len(rows) != 2 || rows[0].QueryID != "9007199254740993" || rows[0].Database != "dispatch" ||
		rows[0].RecentSlowdown != hint || rows[1].RecentSlowdown != nil {
		t.Fatalf("lost or cross-assigned advice: %+v", rows)
	}
	b, err := json.Marshal(rows)
	var payload []map[string]json.RawMessage
	if err != nil || json.Unmarshal(b, &payload) != nil || len(payload) != 2 {
		t.Fatalf("response %s, error %v", b, err)
	}
	want := "{\"calls\":6,\"prior_calls\":26,\"mean_ms\":1400,\"baseline_ms\":35}"
	if string(payload[0]["recent_slowdown"]) != want || payload[1]["recent_slowdown"] != nil {
		t.Fatalf("wire data %s", b)
	}
}
