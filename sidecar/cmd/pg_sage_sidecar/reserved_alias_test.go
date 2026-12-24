package main

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestReservedAliasStoreQuarantine(t *testing.T) {
	env := newMetaReconcileEnv(t)
	old, sibling := env.record(t, "former"), env.record(t, "legal")
	if got := env.reconcile(t); len(got.Added) != 2 || len(got.Errors) != 0 {
		t.Fatalf("prepare registrations: %+v", got)
	}
	other := fleetMgr.GetInstance(sibling.Name)
	ctx := t.Context()
	_, err := env.state.Pool.Exec(ctx, `UPDATE sage.databases SET name='all' WHERE id=$1`, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	records, err := loadDatabasesFromStore(ctx, env.state.Store)
	if err != nil || len(records) != 1 || records[0].ID != sibling.ID {
		t.Fatalf("startup retained an ambiguous alias or dropped the sibling: %d %v",
			len(records), err)
	}
	report := env.reconcile(t)
	if len(report.Removed) != 1 || report.Removed[0] != old.Name ||
		fleetMgr.GetInstance("all") != nil || fleetMgr.GetInstance(old.Name) != nil ||
		fleetMgr.GetInstance(sibling.Name) != other {
		t.Fatalf("bad alias did not leave the fleet safely: %+v", report)
	}
	if again := env.reconcile(t); len(again.Added) != 0 || fleetMgr.InstanceCount() != 1 {
		t.Fatalf("reconcile revived a quarantined registration: %+v", again)
	}
	if rec, err := env.state.Store.Get(ctx, old.ID); err != nil || rec.Name != "all" ||
		rec.DatabaseName != old.DatabaseName || !rec.Enabled {
		t.Fatalf("loading silently rewrote a registration: %v", err)
	}
}

func TestReservedAliasExplicitUpsert(t *testing.T) {
	env := newMetaReconcileEnv(t)
	ctx := t.Context()
	for _, name := range []string{"all", ".", ".."} {
		cfg := config.DatabaseConfig{Name: name, Database: name, Host: "alias.invalid",
			User: "owner", Port: 5432, SSLMode: "require", MaxConnections: 2}
		id, err := upsertFleetDatabase(ctx, env.state.Pool, cfg, "observation")
		if err == nil || id != 0 || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("registered %q through the YAML writer: %d %v", name, id, err)
		}
	}
	if rows, err := env.state.Store.List(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("an invalid alias created metadata: %d %v", len(rows), err)
	}
}
