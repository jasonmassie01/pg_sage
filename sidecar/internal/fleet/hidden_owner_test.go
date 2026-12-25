package fleet

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestReadViewHidesInstanceOwner(t *testing.T) {
	mgr := NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&DatabaseInstance{Name: "staging", InstanceOwner: func() InstanceOwnership {
		return InstanceOwnership{Owner: "prod", Reason: "prod holds the advisory lease"}
	}})
	mgr.RegisterInstance(&DatabaseInstance{Name: "prod"})
	view := mgr.ReadView(map[string]bool{"staging": true})
	row, ok := view.InstanceStatus("staging")
	if !ok || row.Status.Capabilities.InstanceOwner == nil || !row.Status.Capabilities.InstanceOwner.Hidden {
		t.Fatal("expected a hidden owner")
	}
	overview := view.FleetStatus()
	for _, answer := range []any{row, overview, BuildFleetReadiness(overview.Mode, overview.Databases)} {
		body, err := json.Marshal(answer)
		if err != nil || strings.Contains(string(body), "prod") || !strings.Contains(string(body), `"hidden":true`) {
			t.Fatalf("scoped answer = %s, err=%v", body, err)
		}
	}
	full, ok := mgr.InstanceStatus("staging")
	if !ok || full.Status.Capabilities.InstanceOwner.Owner != "prod" {
		t.Fatal("read changed underlying status")
	}
}
