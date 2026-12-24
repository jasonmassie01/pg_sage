//go:build cloudlive

package cloudtel

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLiveAlloyDBPrimaryMetrics exercises one real primary. It has no state to mutate.
// Input, error and concurrency cases live in alloydb_source_test.go.
func TestLiveAlloyDBPrimaryMetrics(t *testing.T) {
	project := os.Getenv("SAGE_TEST_GCP_PROJECT")
	cluster := os.Getenv("SAGE_TEST_ALLOYDB_CLUSTER")
	instance := os.Getenv("SAGE_TEST_ALLOYDB_INSTANCE")
	if project == "" || cluster == "" || instance == "" {
		t.Skip("live metrics require SAGE_TEST_GCP_PROJECT and SAGE_TEST_ALLOYDB_CLUSTER/INSTANCE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	token, err := NewGCPTokenSource(ctx, GCPAuthOptions{
		CredentialsFile: os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"),
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := NewAlloyDBSource(AlloyDBOptions{
		Project: project, Cluster: cluster, Instance: instance, Token: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	sample, err := source.Collect(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := "alloydb:projects/" + project + "/clusters/" + cluster + "/instances/" + instance
	if sample.Resource != want || sample.Provider != "alloydb" || !sample.StorageAutoGrows {
		t.Fatal("AlloyDB metrics did not identify the selected primary and unbounded storage")
	}
	if sample.CPUPct == nil || !validPct(sample.CPUPct.Value) || sample.Connections == nil ||
		sample.FreeableMemoryBytes == nil || sample.MemoryTotalBytes == nil ||
		sample.MemoryTotalSource != MemorySourceMachineTier || sample.MemoryTotalBytes.Value <= 0 {
		t.Fatalf("missing or invalid primary metrics: %v", sample.Missing)
	}
	t.Logf("CHECK-ALLOY-01: PASS cpu=%.2f%% memory=%.0f free=%.0f connections=%.0f",
		sample.CPUPct.Value, sample.MemoryTotalBytes.Value, sample.FreeableMemoryBytes.Value,
		sample.Connections.Value)
}
