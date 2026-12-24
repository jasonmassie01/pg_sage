package api

import (
	"github.com/pg-sage/sidecar/internal/agentguard"
	"testing"
)

func TestConnectAgentProductionNeverDefaultsToLow(t *testing.T) {
	r := connectAgentBody{Tool: "cursor", Name: "editor", Databases: []string{"shop", "test"}}
	target := func(name string) bool { return name == "shop" || name == "test" }
	env, err := connectEnvironment(r, target)
	if err != nil || env != agentguard.EnvProd {
		t.Fatalf("%v %v", env, err)
	}
	r.Production = map[string]bool{"shop": false, "test": false}
	if got, err := connectEnvironment(r, target); err != nil || got != agentguard.EnvStage {
		t.Fatal(got, err)
	}
	for _, names := range [][]string{nil, {"shop", "shop"}, {"*"}, {"shop", "new"}, {"shop"}} {
		r.Databases = names
		if _, err := connectEnvironment(r, target); err == nil {
			t.Fatal("accepted", names)
		}
	}
}
