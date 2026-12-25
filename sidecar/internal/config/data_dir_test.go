package config

import (
	"path/filepath"
	"slices"
	"testing"
)

// No I/O. Resolve candidates separately from the owning executable so
// displaying or validating a config never creates a directory.
func TestDataDirectoryCandidates(t *testing.T) {
	root := filepath.Clean("/var/lib/pg_sage")
	for _, tc := range []struct {
		os   string
		dirs []string
	}{
		{"windows", []string{filepath.Join("local", "pg_sage")}},
		{"darwin", []string{root, filepath.Join("home", "Library", "Application Support", "pg_sage")}},
		{"linux", []string{root, filepath.Join("state", "pg_sage"),
			filepath.Join("home", ".local", "state", "pg_sage")}},
	} {
		got := DataDirectories(tc.os, "home", "local", "state")
		if !slices.Equal(got, tc.dirs) {
			t.Fatalf("%s: %v", tc.os, got)
		}
	}
	if got := DataDirectories("windows", "", "", ""); len(got) != 0 {
		t.Fatalf("relative default %v", got)
	}
}
