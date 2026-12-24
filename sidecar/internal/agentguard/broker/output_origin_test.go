package broker

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/agentguard/classify"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// Real metadata and row suppression are exercised by column_scope_db_test.
// Each classifier is per request and its catalog has no shared mutable state.
func TestOutputRequiresAColumnOriginForNarrowerAccess(t *testing.T) {
	t.Parallel()
	private := classify.Classification{Class: classify.ClassPII, Status: classify.StatusConfirmed, Live: true}
	for _, tc := range []struct {
		env   envbind.Env
		whole columnAction
	}{{envbind.EnvProd, actDeny}, {envbind.EnvDev, actMask}} {
		cols := classify.RelationClasses{RelID: 7, Columns: map[int16]classify.Classification{2: private}}
		c := classifier{b: &Broker{}, env: tc.env, cache: map[uint32]classify.RelationClasses{7: cols}}
		check := func(want columnAction, att uint16) {
			t.Helper()
			fields := []pgconn.FieldDescription{{Name: "item", TableOID: 7, TableAttributeNumber: att}}
			p := c.planOutput(t.Context(), fields, []relation{{OID: 7}}, nil, sqlast.BrokeredRead{})
			if len(p.actions) != 1 || p.actions[0] != want {
				t.Fatalf("%v attribute %d: got %v want %v", tc.env, att, p.actions, want)
			}
		}
		check(tc.whole, 0)
		unknown := c.planOutput(t.Context(), []pgconn.FieldDescription{{Name: "derived"}},
			[]relation{{OID: 7}}, nil, sqlast.BrokeredRead{})
		if len(unknown.actions) != 1 || unknown.actions[0] != tc.whole {
			t.Fatalf("unproven expression allowed: %v", unknown.actions)
		}
		check(actPass, 1)
		check(tc.whole, 2)
		c.cache[7] = classify.RelationClasses{RelID: 7, Table: &private}
		check(tc.whole, 0)
		check(tc.whole, 1)
		c.cache[7] = classify.RelationClasses{RelID: 7}
		check(actPass, 0)
	}
}
