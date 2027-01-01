//go:build perfgate

package main

import (
	"os"
	"path/filepath"
	"runtime/pprof"
	"testing"
)

// profilePerfWindow writes a CPU profile of one part of the steady window
// to PG_SAGE_PERF_PROFILE_DIR, so a gate G offender can be read by function
// (go tool pprof merges the parts). The API calls between the parts are not
// in it, as gate G subtracts them. Without the variable it does nothing.
func profilePerfWindow(t *testing.T, part string) func() {
	t.Helper()
	dir := os.Getenv("PG_SAGE_PERF_PROFILE_DIR")
	if dir == "" {
		return func() {}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("profile directory: %v", err)
	}
	f, err := os.Create(filepath.Join(dir, "steady-"+part+".pprof"))
	if err != nil {
		t.Fatalf("create CPU profile: %v", err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatalf("start CPU profile: %v", err)
	}
	return func() {
		pprof.StopCPUProfile()
		if err := f.Close(); err != nil {
			t.Errorf("close CPU profile: %v", err)
		}
	}
}
