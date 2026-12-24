package provider

import (
	"regexp"
	"strings"
)

var horizonLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// HorizonDBSettingsSQL detects a registered HorizonDB parameter on a custom
// endpoint. An arbitrary two-part name set by a session can fool current_setting
// but is absent from pg_settings. Flexible Server also exposes azure.extensions.
const HorizonDBSettingsSQL = `EXISTS (SELECT 1 FROM pg_catalog.pg_settings
  WHERE name IN ('horizondb_managed_disk.version', 'horizondb_wait_stats.enabled'))`

// IsHorizonDBHost recognizes endpoint names under Azure's HorizonDB zone,
// including pool readers and Private Link aliases. A suffix identifies the
// managed service only. It cannot establish the server's role or permissions.
func IsHorizonDBHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if len(host) > 253 {
		return false
	}
	for i := range len(host) {
		if host[i] > 127 {
			return false
		}
	}
	prefix, ok := strings.CutSuffix(strings.ToLower(host), ".horizondb.azure.com")
	if !ok || prefix == "privatelink" {
		return false
	}
	for label := range strings.SplitSeq(prefix, ".") {
		if !horizonLabel.MatchString(label) {
			return false
		}
	}
	return true
}
