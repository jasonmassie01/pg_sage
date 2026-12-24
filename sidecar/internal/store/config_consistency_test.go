package store

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// structFieldPaths walks a struct type using reflection and returns
// all leaf-level dot-notation paths derived from yaml tags. It
// recurses into nested structs but skips fields without yaml tags,
// fields tagged "-", and slice/map/pointer fields that aren't
// structs.
func structFieldPaths(t reflect.Type, prefix string) []string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var paths []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		// Strip yaml tag options (e.g. ",omitempty").
		if idx := strings.Index(tag, ","); idx != -1 {
			tag = tag[:idx]
		}
		if tag == "" {
			continue
		}

		key := tag
		if prefix != "" {
			key = prefix + "." + tag
		}

		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}

		switch ft.Kind() {
		case reflect.Struct:
			// Recurse into nested structs.
			paths = append(paths, structFieldPaths(ft, key)...)
		case reflect.Slice:
			// Include []string as a leaf (serialized as comma-
			// separated in the config API). Skip complex slice
			// types (e.g. []DatabaseConfig, []RunawayPolicy).
			if ft.Elem().Kind() == reflect.String {
				paths = append(paths, key)
			}
			continue
		case reflect.Map:
			continue
		default:
			paths = append(paths, key)
		}
	}
	return paths
}

// isExcluded returns true if a field path should not be expected
// in api-tagged keys.
func isExcluded(path string) bool {
	if excludedExactKeys[path] || trancheFiveExcludedKeys[path] || trancheSixExcludedKeys[path] {
		return true
	}
	for _, prefix := range excludedPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// TestConfigConsistency_AllowedKeysMatchStruct verifies that every
// leaf field in config.Config (minus excluded infra/connection
// fields) has a corresponding entry in api-tagged keys.
//
// When you add a new field to a Config sub-struct, this test will
// fail until you also add it to api-tagged keys (or explicitly
// exclude it).
func TestConfigConsistency_AllowedKeysMatchStruct(t *testing.T) {
	allPaths := structFieldPaths(
		reflect.TypeOf(config.Config{}), "")

	var missing []string
	for _, path := range allPaths {
		if isExcluded(path) {
			continue
		}
		if _, ok := configKeyTypes()[path]; !ok {
			missing = append(missing, path)
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf(
			"config.Config has %d field(s) not in "+
				"api-tagged keys (add api tags or exclude them "+
				"in config_consistency_test.go):\n  %s",
			len(missing),
			strings.Join(missing, "\n  "))
	}
}

// TestConfigConsistency_AllowedKeysExistInStruct verifies the
// reverse: every key in api-tagged keys corresponds to a real
// yaml-tagged field in config.Config.
func TestConfigConsistency_AllowedKeysExistInStruct(t *testing.T) {
	allPaths := structFieldPaths(
		reflect.TypeOf(config.Config{}), "")
	pathSet := make(map[string]bool, len(allPaths))
	for _, p := range allPaths {
		pathSet[p] = true
	}

	var orphans []string
	for key := range configKeyTypes() {
		if !pathSet[key] {
			orphans = append(orphans, key)
		}
	}

	if len(orphans) > 0 {
		sort.Strings(orphans)
		t.Errorf(
			"api-tagged keys has %d key(s) with no "+
				"matching config.Config field:\n  %s",
			len(orphans),
			strings.Join(orphans, "\n  "))
	}
}

// TestConfigConsistency_ConfigToMapCoversAllAllowedKeys verifies
// that configToMap() emits an entry for every key in
// api-tagged keys.
func TestConfigConsistency_ConfigToMapCoversAllAllowedKeys(
	t *testing.T,
) {
	cfg := &config.Config{
		// Use a valid trust level so the map is well-formed.
		Trust: config.TrustConfig{Level: "observation"},
	}
	m := configToMap(cfg)

	var missing []string
	for key := range configKeyTypes() {
		if _, ok := m[key]; !ok {
			missing = append(missing, key)
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf(
			"configToMap() is missing %d key(s) that "+
				"api-tagged keys defines:\n  %s",
			len(missing),
			strings.Join(missing, "\n  "))
	}
}

// TestConfigConsistency_ConfigToMapOnlyAllowedKeys verifies that
// configToMap() does not emit keys that are absent from
// api-tagged keys. Stale or typo'd keys in configToMap would
// cause silent data that the SET API rejects.
func TestConfigConsistency_ConfigToMapOnlyAllowedKeys(
	t *testing.T,
) {
	cfg := &config.Config{
		Trust: config.TrustConfig{Level: "observation"},
	}
	m := configToMap(cfg)

	var extra []string
	for key := range m {
		if _, ok := configKeyTypes()[key]; !ok {
			extra = append(extra, key)
		}
	}

	if len(extra) > 0 {
		sort.Strings(extra)
		t.Errorf(
			"configToMap() emits %d key(s) not in "+
				"api-tagged keys:\n  %s",
			len(extra),
			strings.Join(extra, "\n  "))
	}
}

// TestConfigConsistency_NoExclusionDrift ensures the exclusion
// lists don't contain entries that no longer exist in the struct.
// Stale exclusions mask real problems.
func TestConfigConsistency_NoExclusionDrift(t *testing.T) {
	allPaths := structFieldPaths(
		reflect.TypeOf(config.Config{}), "")
	pathSet := make(map[string]bool, len(allPaths))
	for _, p := range allPaths {
		pathSet[p] = true
	}

	var stale []string
	for key := range excludedExactKeys {
		if !pathSet[key] {
			stale = append(stale, key)
		}
	}

	if len(stale) > 0 {
		sort.Strings(stale)
		t.Errorf(
			"excludedExactKeys has %d key(s) that no longer "+
				"exist in config.Config — remove them:\n  %s",
			len(stale),
			strings.Join(stale, "\n  "))
	}
}

// TestConfigConsistency_ExcludedAndAllowedAreDisjoint ensures no
// key appears in both the exclusion list and api-tagged keys.
// That would indicate confusion about whether a key is overridable.
func TestConfigConsistency_ExcludedAndAllowedAreDisjoint(
	t *testing.T,
) {
	var overlap []string
	for key := range excludedExactKeys {
		if _, ok := configKeyTypes()[key]; ok {
			overlap = append(overlap, key)
		}
	}

	if len(overlap) > 0 {
		sort.Strings(overlap)
		t.Errorf(
			"%d key(s) appear in BOTH excludedExactKeys and "+
				"api-tagged keys — pick one:\n  %s",
			len(overlap),
			strings.Join(overlap, "\n  "))
	}
}

// TestConfigConsistency_StructFieldPathsReturnsExpectedPaths is a
// sanity check that the reflection walker produces correct paths
// for known fields.
func TestConfigConsistency_StructFieldPathsReturnsExpectedPaths(
	t *testing.T,
) {
	paths := structFieldPaths(
		reflect.TypeOf(config.Config{}), "")
	pathSet := make(map[string]bool, len(paths))
	for _, p := range paths {
		pathSet[p] = true
	}

	// Spot-check a representative sample of expected paths.
	expected := []string{
		"collector.interval_seconds",
		"collector.batch_size",
		"analyzer.slow_query_threshold_ms",
		"analyzer.unused_index_window_days",
		"trust.level",
		"trust.tier3_safe",
		"trust.rollback_threshold_pct",
		"safety.cpu_ceiling_pct",
		"safety.lock_timeout_ms",
		"llm.enabled",
		"llm.model",
		"llm.optimizer.enabled",
		"llm.optimizer.min_query_calls",
		"llm.optimizer_llm.enabled",
		"advisor.enabled",
		"alerting.enabled",
		"alerting.cooldown_minutes",
		"retention.snapshots_days",
	}

	for _, key := range expected {
		if !pathSet[key] {
			t.Errorf(
				"structFieldPaths did not produce expected "+
					"path %q", key)
		}
	}
}

// Add api.public_url, briefing.schedule and llm.daily_tokens. Retire
// value.toil_model_version. Pin both readback and overrides to this count.
const expectedEditableSettings = 123

// TestConfigConsistency_AllowedKeyCount is a tripwire test that
// fails when someone adds or removes a key without updating the
// test. Update the expected count when intentionally changing keys.
func TestConfigConsistency_AllowedKeyCount(t *testing.T) {
	const expectedCount = expectedEditableSettings

	actual := len(configKeyTypes())
	if actual != expectedCount {
		// Build a sorted list for easy diffing.
		keys := make([]string, 0, actual)
		for k := range configKeyTypes() {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		t.Errorf(
			"api-tagged keys count changed: got %d, "+
				"want %d.\nCurrent keys:\n  %s\n\n"+
				"If this is intentional, update "+
				"expectedCount in this test.",
			actual, expectedCount,
			strings.Join(keys, "\n  "))
	}
}

// TestConfigConsistency_ConfigToMapKeyCount is a parallel tripwire
// for configToMap output.
func TestConfigConsistency_ConfigToMapKeyCount(t *testing.T) {
	cfg := &config.Config{
		Trust: config.TrustConfig{Level: "observation"},
	}
	m := configToMap(cfg)

	const expectedCount = expectedEditableSettings

	actual := len(m)
	if actual != expectedCount {
		keys := make([]string, 0, actual)
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		t.Errorf(
			"configToMap() key count changed: got %d, "+
				"want %d.\nCurrent keys:\n  %s\n\n"+
				"If this is intentional, update "+
				"expectedCount in this test.",
			actual, expectedCount,
			strings.Join(keys, "\n  "))
	}
}

// TestConfigConsistency_SymmetricDiff provides a single combined
// view of mismatches between the three registries. Useful as a
// quick summary when other tests fail.
func TestConfigConsistency_SymmetricDiff(t *testing.T) {
	cfg := &config.Config{
		Trust: config.TrustConfig{Level: "observation"},
	}
	m := configToMap(cfg)

	// Collect all keys from both sources.
	allKeys := make(map[string]bool)
	for k := range configKeyTypes() {
		allKeys[k] = true
	}
	for k := range m {
		allKeys[k] = true
	}

	var diffs []string
	for key := range allKeys {
		_, inAllowed := configKeyTypes()[key]
		_, inMap := m[key]

		switch {
		case inAllowed && !inMap:
			diffs = append(diffs,
				fmt.Sprintf(
					"  %s: in api-tagged keys but NOT "+
						"in configToMap()", key))
		case !inAllowed && inMap:
			diffs = append(diffs,
				fmt.Sprintf(
					"  %s: in configToMap() but NOT in "+
						"api-tagged keys", key))
		}
	}

	if len(diffs) > 0 {
		sort.Strings(diffs)
		t.Errorf(
			"registry mismatch between api-tagged keys "+
				"and configToMap():\n%s",
			strings.Join(diffs, "\n"))
	}
}
