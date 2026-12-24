package store

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// Store-level coverage of coercion and readback for every allowed key.
// Actual settings writes and live reload are exercised in internal/api.
func TestConfigConsistency_HotReloadCoversAllAllowedKeys(t *testing.T) {
	testValues := storeReloadInputs()
	for key, vtype := range configKeyTypes() {
		testVal, ok := testValues[vtype]
		if !ok {
			t.Errorf(
				"no test value defined for validation type %q "+
					"(key %q)", vtype, key)
			continue
		}

		cfg := &config.Config{
			Trust: config.TrustConfig{Level: "observation"},
		}

		coerced := coerceValue(key, testVal)
		if coerced == nil {
			t.Errorf("coerceValue(%q, %q) returned nil", key, testVal)
		}

		// Verify configToMap has the key.
		m := configToMap(cfg)
		if _, exists := m[key]; !exists {
			t.Errorf(
				"configToMap missing key %q after building "+
					"default config", key)
		}
	}
}

func storeReloadInputs() map[string]string {
	return map[string]string{
		"int_pos": "42",
		// int_week_minutes is 1-10080 (analyzer.inactive_slot_min_minutes).
		"int_week_minutes":  "42",
		"int_nonneg":        "7",
		"int_min5":          "15",
		"int_class_timeout": "7200",
		"int_vacuum_stall":  "30",
		"pct":               "50",
		"pct1_100":          "75",
		"float01":           "0.5",
		"float_share":       "0.5",
		"bool":              "true",
		"trust_level":       "advisory",
		"exec_mode":         "auto",
		"string":            "test-value",
		// maintenance_window is validated against the policy window grammar.
		"maintenance_window": "weeknights",
		"rule_list":          "unused_indexes,slow_queries",
		"float_pos":          "2.0",
		"float_nonneg":       "0.5",
		"float_pct_pos":      "25.0",
		"float_pct_open":     "25.0", // vacuum-11b
		"policy_profile":     "staffed",
		"clone_provider":     "none",
		"mcp_transport":      "stdio",
		"llm_auth":           "databricks",
		"bool_auto":          "true", // rca-09b
	}
}

// TestConfigConsistency_CoerceValueCoverage ensures coerceValue
// handles every validation type that appears in api-tagged keys.
func TestConfigConsistency_CoerceValueCoverage(t *testing.T) {
	// Collect all unique validation types.
	vtypes := make(map[string]bool)
	for _, vtype := range configKeyTypes() {
		vtypes[vtype] = true
	}

	// Each type must produce a non-string result (except "string"
	// and "trust_level"/"exec_mode" which legitimately return
	// strings).
	testInputs := storeCoercionInputs()

	for vtype := range vtypes {
		input, ok := testInputs[vtype]
		if !ok {
			t.Errorf(
				"validation type %q has no test input — add "+
					"it to testInputs", vtype)
			continue
		}

		// Find any key with this vtype to test coercion.
		var sampleKey string
		for k, v := range configKeyTypes() {
			if v == vtype {
				sampleKey = k
				break
			}
		}

		result := coerceValue(sampleKey, input)
		if result == nil {
			t.Errorf(
				"coerceValue(%q, %q) [type %s] returned nil",
				sampleKey, input, vtype)
			continue
		}

		assertStoreCoercion(t, sampleKey, input, vtype, result)
	}
}

func storeCoercionInputs() map[string]string {
	return map[string]string{
		"int_pos": "10",
		// int_week_minutes is 1-10080 (analyzer.inactive_slot_min_minutes).
		"int_week_minutes":  "10",
		"int_nonneg":        "0",
		"int_min5":          "10",
		"int_class_timeout": "3600",
		"int_vacuum_stall":  "60",
		"pct":               "50",
		"pct1_100":          "50",
		"float01":           "0.5",
		"float_share":       "0.5",
		"bool":              "true",
		"trust_level":       "advisory",
		"exec_mode":         "auto",
		"string":            "hello",
		// maintenance_window is validated against the policy window grammar.
		"maintenance_window": "weeknights",
		"rule_list":          "unused_indexes,slow_queries",
		"float_pos":          "2.0",
		"float_nonneg":       "0.5",
		"float_pct_pos":      "25.0",
		"float_pct_open":     "25.0", // vacuum-11b
		"policy_profile":     "staffed",
		"clone_provider":     "none",
		"mcp_transport":      "stdio",
		"llm_auth":           "databricks",
		"bool_auto":          "true", // rca-09b
	}
}

func assertStoreCoercion(t *testing.T, sampleKey, input, vtype string, result any) {
	t.Helper()
	switch vtype {
	case "int_pos", "int_nonneg", "int_min5", "pct",
		"pct1_100", "int_week_minutes", "int_class_timeout", "int_vacuum_stall":
		if _, ok := result.(int); !ok {
			t.Errorf(
				"coerceValue(%q, %q) [type %s] = %T, "+
					"want int",
				sampleKey, input, vtype, result)
		}
	case "float01", "float_share", "float_pos", "float_nonneg", "float_pct_pos",
		"float_pct_open":
		if _, ok := result.(float64); !ok {
			t.Errorf(
				"coerceValue(%q, %q) [type %s] = %T, "+
					"want float64",
				sampleKey, input, vtype, result)
		}
	case "bool":
		if _, ok := result.(bool); !ok {
			t.Errorf(
				"coerceValue(%q, %q) [type %s] = %T, "+
					"want bool",
				sampleKey, input, vtype, result)
		}
	case "trust_level", "exec_mode", "policy_profile",
		"clone_provider", "mcp_transport", "llm_auth", "string", "maintenance_window",
		"rule_list":
		if _, ok := result.(string); !ok {
			t.Errorf(
				"coerceValue(%q, %q) [type %s] = %T, "+
					"want string",
				sampleKey, input, vtype, result)
		}
	}
}
