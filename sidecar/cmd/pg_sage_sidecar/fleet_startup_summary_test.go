package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// No concurrent calls: bootstrap and stderr are process-global startup state.
// Capture the synchronous control count before asynchronous member retries.
func TestFleetStartupSummaryDoesNotCountFailedDatabases(t *testing.T) {
	for _, configured := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("configured_%d", configured), func(t *testing.T) {
			newFleetFixture(t)
			for i := 0; i < configured; i++ {
				cfg.Databases = append(cfg.Databases, config.DatabaseConfig{
					Name: fmt.Sprintf("invalid-%d", i), Host: "127.0.0.1",
					Database: "unavailable", SSLMode: "invalid-mode",
				})
			}
			prepareFleetLogin(t)
			output := captureFleetStartupLog(t)
			want := fmt.Sprintf("1 of %d configured databases initialized", configured+1)
			if !strings.Contains(output, want) {
				t.Fatalf("startup must distinguish failures; want %q in %d bytes", want, len(output))
			}
			if got := fleetMgr.InstanceCount(); got != configured+1 {
				t.Fatalf("failed definitions must remain visible: got %d, want %d", got, configured+1)
			}
			if control := fleetMgr.GetInstance("control"); control == nil || control.Pool != pool {
				t.Fatal("startup lost the selected login pool")
			}
			for name, instance := range fleetMgr.Instances() {
				if name == "control" {
					continue
				}
				status := instance.SnapshotStatus()
				if instance.Pool != nil || status == nil || status.Error == "" {
					t.Fatal("invalid configuration lost its disconnected error state")
				}
			}
		})
	}
}

func captureFleetStartupLog(t *testing.T) string {
	t.Helper()
	writer, err := os.CreateTemp(t.TempDir(), "fleet")
	if err != nil {
		t.Fatal(err)
	}

	func() {
		previous := swapStderr(writer)
		defer swapStderr(previous)
		initFleetMultiDB()
	}()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(writer.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}
