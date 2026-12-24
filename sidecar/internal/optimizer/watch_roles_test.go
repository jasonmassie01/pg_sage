package optimizer

import (
	"github.com/pg-sage/sidecar/internal/verify"
	"testing"
)

func TestBuildWatchRoles(t *testing.T) {
	roles := watchRoles([]QueryInfo{
		{QueryID: 3, QueryIDs: []int64{3, 4}, Text: "UPDATE app.orders SET amt=2 WHERE id=7"},
		{QueryID: 5, Text: "INSERT INTO app.orders VALUES(1)"},
		{QueryID: 6, Text: "SELECT * FROM app.orders"},
		{QueryID: 7, Text: "BEGIN"},
	}, []Beneficiary{{QueryID: 4}})
	if len(roles) != 4 || roles[4] != verify.RoleBeneficiary || roles[3] != verify.RoleWrite ||
		roles[5] != verify.RoleWrite || roles[6] != verify.RoleRead {
		t.Fatalf("%v", roles)
	}
}
