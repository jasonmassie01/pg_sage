package optimizer

import (
	"github.com/pg-sage/sidecar/internal/sqltoken"
	"github.com/pg-sage/sidecar/internal/verify"
)

func watchRoles(queries []QueryInfo, benefit []Beneficiary) map[int64]string {
	out := make(map[int64]string)
	for _, b := range benefit {
		if b.QueryID != 0 {
			out[b.QueryID] = verify.RoleBeneficiary
		}
	}
	for _, q := range queries {
		ts := sqltoken.Tokenize(q.Text)
		if len(ts) == 0 {
			continue
		}
		var role string
		switch ts[0].Text {
		case "insert", "update", "delete", "merge":
			role = verify.RoleWrite
		case "select":
			role = verify.RoleRead
		default:
			continue
		}
		for _, id := range groupIDs(q) {
			if len(out) >= 128 {
				return out
			}
			if id != 0 && out[id] == "" {
				out[id] = role
			}
		}
	}
	return out
}
