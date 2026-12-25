package config

import (
	"errors"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// The old booleans remain readable during the overlap release. Derive
// both representations together, so a disabled producer cannot reappear
// when the document is read by another version.
var producerSwitches = map[string]string{
	"advisor.enabled":        "advisor:*",
	"advisor.vacuum_enabled": "vacuum_tuning", "advisor.wal_enabled": "wal_tuning",
	"advisor.connection_enabled": "connection_tuning", "advisor.memory_enabled": "memory_tuning",
	"advisor.rewrite_enabled": "query_rewrite", "advisor.bloat_enabled": "bloat_remediation",
	"llm.optimizer.enabled": "optimizer:*", "llm.index_optimizer.enabled": "optimizer:*",
	"tuner.enabled": "tuner:*", "tuning.enabled": "tuning_agent:*", "forecaster.enabled": "forecaster:*",
	"sre.runways.enabled": "runway:*", "rca.enabled": "rca:*", "migration.enabled": "migration:*",
	"migration.activity_polling": "migration:*", "migration.log_detection": "migration_log:*",
	"schema_lint.enabled": "no_row_key", "cloud_telemetry.enabled": "cloud_telemetry:*",
	"provider_advice.enabled": "provider_advice:*", "baseline.enabled": "baseline:*",
	"sre.slo.proxies.enabled": "slo_proxies:*", "sre.change_events.feed_enabled": "change_feed:*",
	"tuner.llm_enabled": "tuner:model", "explain.enabled": "explain:model",
	"sre.llm.enabled": "sre:model", "rca.narration_enabled": "rca:model",
}

func mergeSettings(root *yaml.Node) error {
	if err := mergeCloneAge(root); err != nil {
		return err
	}
	if err := mergeSwitches(root); err != nil {
		return err
	}
	if err := mergePatterns(root); err != nil {
		return err
	}
	return nil
}

func settingNode(root *yaml.Node, key string) *yaml.Node {
	v, _ := nodeAtPath(root, strings.Split(key, "."))
	return v
}

func writeSetting(root *yaml.Node, key string, value any) error {
	var n yaml.Node
	if err := n.Encode(value); err != nil {
		return err
	}
	setNodeAtPath(root, strings.Split(key, "."), &n)
	return nil
}

func mergeCloneAge(root *yaml.Node) error {
	limit := 0
	const maxAge = "clone.max_clone_age_minutes"
	paths := []string{maxAge, "clone.neon.ttl_minutes", "clone.lakebase.ttl_minutes", "clone.aurora.ttl_minutes"}
	for _, key := range paths {
		n := settingNode(root, key)
		if n == nil || n.Tag == "!!null" {
			continue
		}
		var minutes int
		if n.Decode(&minutes) != nil || minutes <= 0 {
			return nil
		} // Keep invalid input for the existing validator.
		if limit == 0 || minutes < limit {
			limit = minutes
		}
	}
	if limit == 0 {
		return nil
	}
	for _, key := range paths {
		if key != maxAge && settingNode(root, key) == nil {
			continue
		}
		if key == "clone.aurora.ttl_minutes" && limit < 30 {
			continue
		}
		if err := writeSetting(root, key, limit); err != nil {
			return err
		}
	}
	return nil
}

func mergePatterns(root *yaml.Node) error {
	const target = "analyzer.lock_chain.safe_patterns"
	var old, combined []string
	node := settingNode(root, "runaway.safe_patterns")
	if node == nil {
		return nil
	}
	if err := node.Decode(&old); err != nil {
		return errors.New("runaway.safe_patterns needs a list")
	}
	if v := settingNode(root, target); v != nil && v.Decode(&combined) != nil {
		return errors.New("analyzer.lock_chain.safe_patterns needs a list")
	}
	for _, value := range old {
		if !slices.Contains(combined, value) {
			combined = append(combined, value)
		}
	}
	if len(combined) == 0 {
		return nil
	}
	return writeSetting(root, target, combined)
}

func switchNames() []string {
	keys := make([]string, 0, len(producerSwitches))
	for key := range producerSwitches {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func mergeSwitches(root *yaml.Node) error {
	const target = "analyzer.disabled_rules"
	var groups []string
	if n := settingNode(root, target); n != nil && n.Decode(&groups) != nil {
		return errors.New("analyzer.disabled_rules needs a list")
	}
	for _, key := range switchNames() {
		group := producerSwitches[key]
		n := settingNode(root, key)
		if key == "llm.index_optimizer.enabled" && settingNode(root, "llm.optimizer.enabled") != nil {
			continue
		}
		if n != nil && n.Tag == "!!bool" && strings.EqualFold(n.Value, "false") && !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
	}
	for _, key := range switchNames() {
		group := producerSwitches[key]
		if !slices.Contains(groups, group) || key == "llm.index_optimizer.enabled" || key == "schema_lint.enabled" {
			continue
		}
		if key == "migration.enabled" && settingNode(root, "migration.activity_polling") != nil {
			continue
		}
		if err := writeSetting(root, key, false); err != nil {
			return err
		}
	}
	if len(groups) == 0 {
		return nil
	}
	return writeSetting(root, target, groups)
}

// Validate before rewriting. Otherwise removing a retired setting can
// suppress a duplicate-key error, or a disabled group can overwrite a bad
// switch before the strict decoder gets to see it.
func validateBeforeMerge(root *yaml.Node) error {
	var decoded map[string]any
	if root.Decode(&decoded) != nil {
		return errors.New("duplicate or invalid YAML setting")
	}
	for key := range producerSwitches {
		node := settingNode(root, key)
		if node == nil || node.Tag == "!!null" {
			continue
		}
		var enabled bool
		if node.Decode(&enabled) != nil {
			return errors.New(key + " needs a boolean")
		}
	}
	return nil
}

func translateSettings(raw string) (string, []KeyNote, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return "", nil, err
	}
	if len(doc.Content) == 0 || hasAliases(&doc) {
		return raw, nil, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return raw, nil, nil
	}
	if err := validateBeforeMerge(root); err != nil {
		return "", nil, err
	}
	var notes []KeyNote
	walkSettings(root, "", &notes)
	if len(notes) == 0 && settingNode(root, "analyzer.disabled_rules") == nil {
		return raw, nil, nil
	}
	if err := mergeSettings(root); err != nil {
		return "", nil, err
	}
	cleaned, err := yaml.Marshal(&doc)
	return string(cleaned), notes, err
}
