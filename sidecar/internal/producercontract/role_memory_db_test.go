//go:build integration

package producercontract

import (
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/rolework"
	"testing"
)

// A stored recommendation cannot provide the missing telemetry itself.
// The real executor must refuse even an otherwise well-shaped statement.
func TestMeasuredRoleMemoryFailsClosedOnEmptyHost(t *testing.T) {
	db, e := plant(t)
	var name string
	if err := db.QueryRow(t.Context(), "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	sample := rolework.Sample{Database: name, Role: "app", OID: 6, Connections: 100,
		PriorKB: 4096, Calls: 3, Bytes: 10 << 30, Queries: []int64{8}, Epoch: 29}
	p, ok := rolework.Offer(sample, 16<<30, 512)
	if !ok {
		t.Fatal("valid offer refused")
	}
	f := analyzer.MeasuredRoleMemory(p)
	if executor.ActionTypeForSQL(f.RecommendedSQL) != "promote_role_work_mem" ||
		f.RollbackSQL != p.Undo() || f.Detail[analyzer.DetailApprovalRequired] == nil {
		t.Fatalf("role-memory contract %+v", f)
	}
	id := save(t, db, f, f.RecommendedSQL, f.RollbackSQL)
	action, err := e.ExecuteFinding(t.Context(), id, f.RecommendedSQL, f.RollbackSQL, nil)
	if err == nil || action != 0 {
		t.Fatalf("unmeasured setting executed: %d %v", action, err)
	}
	var changed bool
	err = db.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_db_role_setting
        WHERE setdatabase=(SELECT oid FROM pg_database WHERE datname=current_database())
        AND 'work_mem=40MB'=ANY(setconfig))`).Scan(&changed)
	if err != nil || changed {
		t.Fatalf("catalog changed=%v %v", changed, err)
	}
}
