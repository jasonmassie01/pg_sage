//go:build integration

package advisor

import (
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Expose actual producer output to an external test without adding an
// advisor -> executor -> tuner -> advisor import cycle.
func ConfigRowsForContract(category, sql, platform, db string) []analyzer.Finding {
	rows := recFindings(category, map[string]any{
		"recommended_sql": sql, "rationale": "recent workload", "object": "orders"}, nil)
	return GateConfigFindings(rows, 16<<30, platform, db, []collector.PGSetting{
		{Name: "work_mem", Context: "user", Unit: "kB", Setting: "4096"},
		{Name: "idle_in_transaction_session_timeout", Context: "user", Setting: "0", Unit: "ms"}})
}

func WALRowsForContract(measured bool) []analyzer.Finding {
	bytes := float64(2 << 30)
	f := walWindowFacts{known: measured, walPerTimeout: &bytes, checkpointTimeout: 5 * time.Minute,
		measured: time.Hour}
	rows := ConfigRowsForContract("wal_tuning", "ALTER SYSTEM SET max_wal_size = '1GB'", "", "")
	return filterUnsafeMaxWALSize(rows, walCurrent{bytes: 1 << 30, known: true}, walSizeFloor(f), f, nil)
}
