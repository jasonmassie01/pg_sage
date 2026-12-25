package config

import "path/filepath"

// DataDirectories lists locations in service-first order. Explicit paths
// are never replaced or silently redirected. Only startup creates a path.
func DataDirectories(platform, home, local, state string) []string {
	if platform == "windows" {
		if local != "" {
			return []string{filepath.Join(local, "pg_sage")}
		}
		return nil
	}
	paths := []string{filepath.Clean("/var/lib/pg_sage")}
	if platform == "darwin" {
		if home != "" {
			paths = append(paths, filepath.Join(home, "Library", "Application Support", "pg_sage"))
		}
		return paths
	}
	if state != "" {
		paths = append(paths, filepath.Join(state, "pg_sage"))
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".local", "state", "pg_sage"))
	}
	return paths
}
