package executor

import (
	"github.com/pg-sage/sidecar/internal/permission"
	"testing"
)

func TestChangeAnswerScopeFromLiveTarget(t *testing.T) {
	pool, ctx := requireDB(t)
	e := stuckExecutor(t, pool)
	e.WithDatabaseName("shop")
	e.WithPermission(permission.NewStore(pool, pool, "shop", ""))
	key, err := e.AnswerTarget(ctx, "ANALYZE sage.findings", "critical")
	if err != nil || !key.Table || key.Object != "sage.findings" || key.CanDeclineTable() ||
		key.Urgency != "now" || key.Hours() != 1 {
		t.Fatalf("urgent target %+v %v", key, err)
	}
	key, err = e.AnswerTarget(ctx, "ANALYZE sage.findings", "warning")
	if err != nil || !key.CanDeclineTable() || key.Kind != "upkeep" || key.Hours() != 168 {
		t.Fatalf("target %+v %v", key, err)
	}
	other, err := e.AnswerTarget(ctx, "SELECT pg_cancel_backend(1234)", "info")
	if err != nil || other.CanDeclineTable() || other.Urgency != "tidy" {
		t.Fatalf("session %+v %v", other, err)
	}
}
