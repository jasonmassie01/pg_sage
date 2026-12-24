package main

import (
	"strings"
	"testing"
)

// Each detector is test-local. The live monitoring test exercises the database.
func TestHorizonDBProbeCatalogOrder(t *testing.T) {
	if len(providerProbes) != 5 || providerProbes[4].Provider != "azure" {
		t.Fatal("the last of five statements must still handle Azure")
	}
	sql := strings.ToLower(strings.Join(strings.Fields(providerProbes[4].SQL), " "))
	positions := []string{"from pg_catalog.pg_settings", "where name in (",
		"'horizondb_managed_disk.version'", "'horizondb_wait_stats.enabled'",
		"then 'horizondb'", "'azure.extensions'", "'neon.tenant_id'", "'supabase_admin'"}
	rest := sql
	for _, marker := range positions {
		_, tail, ok := strings.Cut(rest, marker)
		if !ok {
			t.Fatalf("missing or misordered %q in %s", marker, sql)
		}
		rest = tail
	}
	if strings.Contains(sql, "current_setting('horizondb") {
		t.Fatal("an ad hoc setting cannot identify HorizonDB")
	}
}

func TestHorizonDBProbeResults(t *testing.T) {
	for _, tc := range []struct {
		answer probeAnswer
		want   string
		failed bool
	}{
		{probeAnswer{value: textValue("horizondb")}, "horizondb", false},
		{probeAnswer{value: textValue("azure")}, "azure", false},
		{probeAnswer{}, providerSelfManaged, false},
		{probeAnswer{err: pgError("42501")}, providerUnknown, true},
	} {
		q := &scriptedProbeQuerier{answers: map[string]probeAnswer{
			"aurora_version":         {err: undefinedFunction()},
			"pg_catalog.pg_settings": tc.answer,
		}}
		got, err := newProviderDetector(q).probeOnce(t.Context())
		if got != tc.want || (err != nil) != tc.failed || q.callCount() != 5 {
			t.Errorf("want %s, got %s, err=%v calls=%d", tc.want, got, err, q.callCount())
		}
	}
}
