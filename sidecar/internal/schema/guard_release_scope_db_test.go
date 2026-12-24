package schema

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Simulate a database that has both an open review and a completed decision
// at upgrade. Bootstrap owns migration locking and parallel boot coverage.
func TestGuardReleaseScopePreservesHistoryAcrossRestart(t *testing.T) {
	pool := freshSchemaPool(t, "release_upgrade")
	ctx := t.Context()
	_, err := pool.Exec(ctx, `ALTER TABLE sage.guard_unfreeze_requests
 DROP COLUMN IF EXISTS review_scope;
 DELETE FROM sage.schema_migrations WHERE id='ddlGuardReleaseScope';
 WITH flag AS (
 INSERT INTO sage.guard_freezes (scope,target,reason,set_by)
 VALUES('database','release-history','drill','first') RETURNING id)
 INSERT INTO sage.guard_unfreeze_requests(scope,target,freeze_id,requested_by,
 requested_by_user,reason,expires_at,status,approved_by_user,approved_by,decided_at)
 SELECT 'database','release-history',id,'first',7,'drill',now()+interval '1 day',s,
 CASE WHEN s='applied' THEN 8 END,CASE WHEN s='applied' THEN 'second' END,
 CASE WHEN s='applied' THEN now() END
 FROM flag CROSS JOIN (VALUES('pending'),('applied')) x(s)`)
	require.NoError(t, err)
	var file uint32
	err = pool.QueryRow(ctx, `SELECT pg_relation_filenode('sage.guard_unfreeze_requests')`).
		Scan(&file)
	require.NoError(t, err)
	require.NoError(t, Bootstrap(ctx, pool))
	checkLegacyReviews(t, pool, file)
	cfg := pool.Config()
	pool.Close()
	restarted, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer restarted.Close()
	require.NoError(t, Bootstrap(ctx, restarted))
	checkLegacyReviews(t, restarted, file)
}

func checkLegacyReviews(t *testing.T, pool *pgxpool.Pool, file uint32) {
	t.Helper()
	var valid bool
	err := pool.QueryRow(t.Context(), `SELECT
 (SELECT count(*)=1 FROM sage.schema_migrations WHERE id='ddlGuardReleaseScope')
 AND pg_relation_filenode('sage.guard_unfreeze_requests')=$1
 AND count(*)=2 AND bool_and(review_scope IS NULL)
 AND bool_and(requested_by_user=7 AND requested_by='first' AND reason='drill')
 AND count(*) FILTER (WHERE status='pending' AND approved_by_user IS NULL
 AND decided_at IS NULL)=1
 AND count(*) FILTER (WHERE status='applied' AND approved_by_user=8
 AND approved_by='second' AND decided_at IS NOT NULL)=1
 FROM sage.guard_unfreeze_requests WHERE target='release-history'`, file).Scan(&valid)
	require.NoError(t, err)
	require.True(t, valid)
}
