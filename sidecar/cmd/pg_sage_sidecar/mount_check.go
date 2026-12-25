package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/reach"
)

func selectDataDir(c *config.Config) {
	if c.DataDir == "" {
		home, _ := os.UserHomeDir()
		choices := config.DataDirectories(runtime.GOOS, home, os.Getenv("LOCALAPPDATA"),
			os.Getenv("XDG_STATE_HOME"))
		for _, dir := range choices {
			if !filepath.IsAbs(dir) {
				continue
			}
			// An existing key takes precedence over choosing a new location.
			if _, err := os.Lstat(filepath.Join(dir, encryptionKeyFileName)); err == nil ||
				ensureWritableDir(dir) == nil {
				c.DataDir = dir
				break
			}
		}
	}
	if c.DataDir != "" {
		logInfo("startup", "data directory: %s", c.DataDir)
	}
}

var unnamedVolume = regexp.MustCompile(`(?:^|/)[0-9a-fA-F]{64}(?:/|$)`)

// The longest matching mount owns this directory. A root overlay alone
// provides no persistence. Source and root both vary by storage driver.
func volatileMount(dir, table string) bool {
	longest := 0
	temporary := true
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		point := strings.ReplaceAll(fields[4], `\040`, " ")
		if point == "/" || len(point) <= longest ||
			(dir != point && !strings.HasPrefix(dir, point+"/")) {
			continue
		}
		longest = len(point)
		temporary = strings.Contains(line, "kubernetes.io~empty-dir") ||
			strings.Contains(line, " - tmpfs ") || unnamedVolume.MatchString(fields[3])
	}
	return temporary
}

func temporaryKeyLocation(c *config.Config) bool {
	if c == nil || c.DataDir == "" || !reach.InContainer() {
		return false
	}
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		logWarn("security", "cannot determine whether the data directory is persistent")
		return true
	}
	return volatileMount(filepath.Clean(c.DataDir), string(info))
}
