package policy

import (
	"github.com/pg-sage/sidecar/internal/permission"
	"testing"
	"time"
)

func TestIndexStatementControlsPermissionEvenAfterLearning(t *testing.T) {
	now := time.Now()
	row := permission.Record{Level: permission.ActFor, LearningStarted: now.AddDate(0, 0, -30)}
	for _, tc := range []struct {
		sql    string
		kind   permission.Kind
		hazard permission.Hazard
	}{
		{"CREATE INDEX CONCURRENTLY a ON t(n)", permission.IndexAdd, permission.NoHazard},
		{"CREATE UNIQUE INDEX CONCURRENTLY a ON t(n)", permission.Schema, permission.NoHazard},
		{"CREATE INDEX a ON t(n)", permission.IndexAdd, permission.BlocksWrites},
	} {
		request := validIndexRequest()
		request.SQL = tc.sql
		in := permissionInput(row, request, now)
		if in.Kind != tc.kind || in.Hazard != tc.hazard || permission.Decide(in).Verdict != permission.Ask {
			t.Errorf("unsafe or misclassified %s, input %+v", tc.sql, in)
		}
	}
}
