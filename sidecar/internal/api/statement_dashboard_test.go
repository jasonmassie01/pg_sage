package api

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/agenttools"
	"github.com/pg-sage/sidecar/internal/querystore"
)

func TestAGT05SignedInDashboard(t *testing.T) {
	res := querystore.TopResult{Queries: []querystore.WindowStat{
		{QueryID: 1}, {QueryID: 2}, {QueryID: 3}}}
	texts := map[int64]agenttools.Statement{
		1: {Query: "/* example */ DO $$ fixture $$"},
		2: {Query: "SELECT 'shown'"},
		3: {Query: "ALTER /* example */ ROLE fixture"},
	}
	rows, n, reason := mergeTopTexts("orders", res, texts, nil, 3)
	if n != 0 || reason != "" || len(rows) != 3 || rows[0].Query != "DO (text hidden)" ||
		rows[1].Query != texts[2].Query || rows[2].Query != "ALTER ROLE (text hidden)" {
		t.Fatalf("dashboard text: %+v, excluded %d, reason %s", rows, n, reason)
	}
}
