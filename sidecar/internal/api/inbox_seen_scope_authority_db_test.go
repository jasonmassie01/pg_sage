package api

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A fresh viewer session can still see this database. It must not complete
// the visit that an earlier admin session started, even for the same user.
func TestInboxSeenScopeAdminToViewerRequiresFreshVisit(t *testing.T) {
	f := visitSetup(t, false)
	f.exec(t, `UPDATE sage.users SET role='admin' WHERE id=$1`, f.user.ID)
	f.user.Role = auth.RoleAdmin
	admin := f.read(t, visitDB, nil)
	f.exec(t, `UPDATE sage.users SET role='viewer' WHERE id=$1`, f.user.ID)
	f.call(t, visitPath, visitMark(admin, visitTime), 404)
	f.user.Role = auth.RoleViewer
	f.call(t, visitPath, visitMark(admin, visitTime), 409)
	f.global(t, nil)
	f.assertSlots(t, 0)
	viewer := f.read(t, visitDB, nil)
	require.NotEqual(t, admin, viewer)
	f.call(t, visitPath, visitMark(viewer, visitTime), 200)
	f.read(t, visitDB, visitTime)
	f.assertSlots(t, 1)
}

func TestInboxSeenScopeLaterGrantNeedsNewVisit(t *testing.T) {
	f := visitSetup(t, false)
	before := f.read(t, visitDB, nil)
	f.exec(t, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
 VALUES ($1,$2,'operator')`, f.user.ID, visitDB)
	f.call(t, visitPath, visitMark(before, visitTime), 409)
	granted := f.read(t, visitDB, nil)
	require.NotEqual(t, before, granted)
	f.exec(t, `UPDATE sage.user_database_grants SET role='viewer'
 WHERE user_id=$1 AND database_name=$2`, f.user.ID, visitDB)
	f.call(t, visitPath, visitMark(granted, visitTime), 409)
	lower := f.read(t, visitDB, nil)
	require.NotEqual(t, granted, lower)
	f.exec(t, `DELETE FROM sage.user_database_grants WHERE user_id=$1`, f.user.ID)
	f.call(t, visitPath, visitMark(lower, visitTime), 409)
	f.assertSlots(t, 0)
	f.global(t, nil)
}

func TestInboxSeenScopeRegrantExpiresOnlyItsOwnTab(t *testing.T) {
	f := visitSetup(t, false)
	f.register(t, "audit", planDB(t, "visitsibling"), false)
	const insert = `INSERT INTO sage.user_database_grants(user_id,database_name,role)
 VALUES($1,$2,'viewer')`
	f.exec(t, insert, f.user.ID, visitDB)
	f.exec(t, insert, f.user.ID, "audit")
	old := f.read(t, visitDB, nil)
	sibling := f.read(t, "audit", nil)
	f.exec(t, `DELETE FROM sage.user_database_grants WHERE user_id=$1 AND database_name=$2`,
		f.user.ID, visitDB)
	f.call(t, visitPath, visitMark(old, visitTime), 404)
	f.exec(t, insert, f.user.ID, visitDB)
	f.call(t, visitPath, visitMark(old, visitTime), 409)
	fresh := f.read(t, visitDB, nil)
	require.NotEqual(t, old, fresh)
	require.Equal(t, sibling, f.read(t, "audit", nil))
	f.call(t, "?database=audit", visitMark(sibling, visitTime), 200)
	f.assertSlots(t, 1)
	f.read(t, visitDB, nil)
	f.global(t, nil)
	f.call(t, visitPath, visitMark(fresh, visitTime), 200)
	f.assertSlots(t, 2)
	f.read(t, "audit", visitTime)
	f.read(t, visitDB, visitTime)
}
