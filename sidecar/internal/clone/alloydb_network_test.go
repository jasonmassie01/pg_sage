package clone_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/clone"
)

func TestAlloyDB_PSCSourceUsesOnlyWritableFields(t *testing.T) {
	t.Parallel()
	f, base := newAlloyDBFake(t)
	f.sourceCluster = func(c map[string]any) {
		delete(c, "networkConfig")
		c["pscConfig"] = map[string]any{
			"pscEnabled": true, "serviceOwnedProjectNumber": "123456789",
		}
	}
	f.sourcePrimary = func(in map[string]any) {
		delete(in, "ipAddress")
		in["pscInstanceConfig"] = map[string]any{"serviceAttachmentLink": "source"}
	}
	c, err := createADB(t, base, func(cfg *clone.AlloyDBRestoreConfig) {
		cfg.Production = func(context.Context) (clone.AlloyDBProduction, error) {
			return clone.AlloyDBProduction{DSN: "host=" + adbPublicIP + " dbname=shop sslmode=require"}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	cl, _ := f.body("restore " + adbName)["cluster"].(map[string]any)
	if !reflect.DeepEqual(cl["pscConfig"], map[string]any{"pscEnabled": true}) ||
		cl["network"] != nil || cl["networkConfig"] != nil {
		t.Fatalf("PSC restore fields: %v", cl)
	}
	primary := f.body("instance " + adbName + "/" + adbName)
	got, ok := f.instance(adbName, adbName)
	if !ok || got.Public == "" || !strings.Contains(c.DSN, got.Public) ||
		primary["pscInstanceConfig"] != nil || got.Public == adbPublicIP {
		t.Fatalf("expected a new public IP without source PSC endpoints: %v", primary)
	}
}

func TestAlloyDB_RequiresUnambiguousSourceNetwork(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(map[string]any){
		"absent": func(c map[string]any) { delete(c, "networkConfig") },
		"disabled": func(c map[string]any) {
			delete(c, "networkConfig")
			c["pscConfig"] = map[string]any{"pscEnabled": false, "serviceOwnedProjectNumber": "123"}
		},
		"missing network": func(c map[string]any) { c["networkConfig"] = map[string]any{"unused": true} },
		"conflict":        func(c map[string]any) { c["pscConfig"] = map[string]any{"pscEnabled": true} },
	} {
		f, base := newAlloyDBFake(t)
		f.sourceCluster = edit
		_, err := createADB(t, base, nil)
		if !errors.Is(err, clone.ErrNotAlloyDBCluster) || len(f.mutating()) != 0 {
			t.Errorf("%s: expected source refusal before mutation, got %v %v", name, err, f.mutating())
		}
	}
}

func TestAlloyDB_PrimaryRetainsTLSAndRestrictsPublicAccess(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"private", "enablePublicIp", "enableOutboundPublicIp"} {
		f, base := newAlloyDBFake(t)
		tls := map[string]any{"sslMode": "ENCRYPTED_ONLY", "caSource": "CA_SOURCE_MANAGED"}
		client := map[string]any{"sslConfig": tls, "requireConnectors": true}
		network := map[string]any{"allocatedIpRangeOverride": "private-range"}
		if mode != "private" {
			network[mode] = true
		}
		if mode == "enablePublicIp" {
			network["authorizedExternalNetworks"] = []any{map[string]any{"cidrRange": "203.0.113.8/32"}}
		}
		f.sourcePrimary = func(in map[string]any) {
			src := map[string]any{"network": adbVPC}
			for k, v := range network {
				src[k] = v
			}
			in["networkConfig"] = src
			in["clientConnectionConfig"] = client
			in["databaseFlags"] = map[string]any{"other": "on"}
			if mode != "enablePublicIp" {
				delete(in, "publicIpAddress")
			}
		}
		if _, err := createADB(t, base, nil); err != nil {
			t.Fatal(err)
		}
		primary := f.body("instance " + adbName + "/" + adbName)
		var flags any
		if mode != "private" {
			flags = map[string]any{"password.enforce_complexity": "on"}
		}
		if !reflect.DeepEqual(primary["networkConfig"], network) ||
			!reflect.DeepEqual(primary["clientConnectionConfig"], client) ||
			!reflect.DeepEqual(primary["databaseFlags"], flags) {
			t.Errorf("%s: unexpected network, client policy or flags: %v", mode, primary)
		}
	}
}

func TestAlloyDB_LegacyNetworkStillUsesPSA(t *testing.T) {
	t.Parallel()
	f, base := newAlloyDBFake(t)
	f.sourceCluster = func(c map[string]any) {
		delete(c, "networkConfig")
		c["network"] = adbVPC
		c["pscConfig"] = map[string]any{"pscEnabled": false}
	}
	if _, err := createADB(t, base, nil); err != nil {
		t.Fatal(err)
	}
	cl, _ := f.body("restore " + adbName)["cluster"].(map[string]any)
	if cl["network"] != adbVPC || cl["networkConfig"] != nil || cl["pscConfig"] != nil {
		t.Fatalf("unexpected legacy network: %v", cl)
	}
}

// Direct-IP rehearsals do not need executeSql. The service default admits
// Google internal services, even if the source explicitly denied them.
func TestAlloyDB_RestoredPrimaryDisablesDataAPI(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"", "DISABLED", "ENABLED",
		"DEFAULT_DATA_API_ENABLED_FOR_GOOGLE_CLOUD_SERVICES"} {
		f, base := newAlloyDBFake(t)
		f.sourcePrimary = func(in map[string]any) {
			if mode != "" {
				in["dataApiAccess"] = mode
			}
		}
		if _, err := createADB(t, base, nil); err != nil {
			t.Fatalf("source dataApiAccess %q: %v", mode, err)
		}
		body := f.body("instance " + adbName + "/" + adbName)
		if got := body["dataApiAccess"]; got != "DISABLED" {
			t.Errorf("source %q: primary dataApiAccess = %v, want DISABLED", mode, got)
		}
	}
}

// The API may still omit the timestamp when continuous backups are pending.
func TestAlloyDB_NoRecoveryTimestampPreventsCreation(t *testing.T) {
	t.Parallel()
	f, base := newAlloyDBFake(t)
	f.sourceCluster = func(out map[string]any) {
		delete(out, "continuousBackupInfo")
	}
	_, err := createADB(t, base, nil)
	if !errors.Is(err, clone.ErrCloneUnavailable) ||
		!strings.Contains(err.Error(), "no earliest restorable time") || len(f.mutating()) != 0 {
		t.Fatalf("missing recovery boundary: err=%v, writes=%v", err, f.mutating())
	}
}
