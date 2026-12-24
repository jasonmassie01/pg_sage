package schema

import (
	"errors"
	"strings"
	"testing"
)

// Pure version comparison. Serialization of migration writers is covered
// by the bootstrap advisory lock integration tests.
func TestReleaseFloor(t *testing.T) {
	for _, tc := range []struct {
		build, floor string
		refuse       bool
	}{
		{"dev", "3.0.0", false}, {"2.8.0", "3.0.0", true}, {"v2.8.0", "2.8.0", false},
		{"2.8.0", "2.10.0", true}, {"2.8.0-rc1", "2.8.0", false}, {"2.8.0", "", false},
		{"2.8.0", "unsafe", true},
	} {
		err := compatibleRelease(tc.build, tc.floor)
		if (err != nil) != tc.refuse {
			t.Fatalf("build %s floor %s: %v", tc.build, tc.floor, err)
		}
	}
	var need *RequiresRelease
	if !errors.As(compatibleRelease("2.8.0", "3.0.0"), &need) || need.Version != "3.0.0" {
		t.Fatal("missing recovery version")
	}
}

func TestHistoryOnlyStoresPublicKey(t *testing.T) {
	step := pinnedMigration(t, 223, "ddlRetiredKey")
	for _, v := range []string{"sage.retired_key", "public_key", "purpose", "retired_by", "reason"} {
		if !strings.Contains(step.sql, v) {
			t.Fatalf("missing %q", v)
		}
	}
	if strings.Contains(step.sql, "private_key") {
		t.Fatal("do not archive private keys")
	}
}

func TestReleaseGuardRunsBeforeBootstrapWrites(t *testing.T) {
	pool, ctx := requireDB(t)
	bootstrapWithRetry(t, ctx, pool)
	previous := buildVersion()
	SetBuildVersion("2.8.0")
	defer SetBuildVersion(previous)
	if _, err := pool.Exec(ctx, `UPDATE sage.schema_migrations SET pg_sage_version='3.0.0'
 WHERE id=$1`, oldestID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, `UPDATE sage.schema_migrations SET pg_sage_version=$1
  WHERE id=$2`, OldestCompatible, oldestID); err != nil {
			t.Error(err)
		}
	}()
	var required *RequiresRelease
	if !errors.As(Bootstrap(ctx, pool), &required) || required.Version != "3.0.0" {
		t.Fatal("bootstrap accepted an incompatible release")
	}
	var got string
	err := pool.QueryRow(ctx, `SELECT pg_sage_version FROM sage.schema_migrations WHERE id=$1`,
		oldestID).Scan(&got)
	if err != nil || got != "3.0.0" {
		t.Fatalf("changed floor %q: %v", got, err)
	}
}

// The pinned ledger includes the config, incident and audit steps that
// Bootstrap dispatches separately from the ordinary migration list.
func TestUnknownStepsRecognizeWholeLedger(t *testing.T) {
	if n := unknownStepCount(nil); n != 0 {
		t.Fatalf("empty ledger has %d unknown steps", n)
	}
	entries, _ := goldenChecksums(t)
	entries[ledgerCatalogID] = "catalog"
	entries[oldestID] = ""
	if n := unknownStepCount(entries); n != 0 {
		t.Fatalf("current release reports %d of its own ledger rows as newer", n)
	}
	entries["auditchain.NewFutureField"] = "future"
	entries["ddlConfigUserKeysV2"] = ""
	if n := unknownStepCount(entries); n != 2 {
		t.Fatalf("got %d unknown steps, want exactly both future ids", n)
	}
}
