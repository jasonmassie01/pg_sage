package config

// KeyClass says whether pg_sage may derive a configuration key itself
// (roadmap phase 3, self-configuration). The classification is data:
// settings_map.txt, checked against key_classes.txt in tests.
type KeyClass string

const (
	// KeySafetyCritical keys are never derived: trust and approval,
	// action authority, verification that feeds trust, credentials,
	// endpoints, LLM provider and keys, and the self_config switch itself.
	KeySafetyCritical KeyClass = "safety_critical"
	// KeyOperatorPreference keys are never derived: what the operator
	// declares (notification routes, windows, capacities, feature switches).
	KeyOperatorPreference KeyClass = "operator_preference"
	// KeyDerivable keys may be derived per database from evidence, within
	// bounds that never widen authority or spend, when the operator leaves
	// them unset.
	KeyDerivable KeyClass = "derivable"
)

// KeyClassOf returns the self-configuration class of a key path (as in
// FieldLifecycles and DatabaseFieldLifecycles); false when unclassified.
func KeyClassOf(path string) (KeyClass, bool) {
	row, ok := settingMap()[path]
	return row.class, ok
}
