package config

import "testing"

// No concurrent access. Each case loads an isolated process configuration.
func retiredToilNotice(c *Config, key string) bool {
	for _, n := range c.OldSettings() {
		if n.Key == key && n.Fate == "unread" && n.Value == "" && n.Text != "" {
			return true
		}
	}
	return false
}

func TestRetiredToilVersionOnlyGivesMigrationGuidance(t *testing.T) {
	const key = "value.toil_model_version"
	const env = "SAGE_VALUE_TOIL_MODEL_VERSION"
	if _, ok := LookupKey(key); ok {
		t.Fatal("retired setting is still overridable")
	}
	for _, v := range []string{"0", "-1", "2", "1073741825", "no-number"} {
		c, _, err := loadWithWarnings(t, "value:\n  toil_model_version: "+v+"\n")
		if err != nil || c.Value.ToilModelVersion != DefaultToilModelVersion ||
			!retiredToilNotice(c, key) {
			t.Fatalf("old setting %q should give migration guidance: %v", v, err)
		}
	}
	t.Setenv(env, "obsolete")
	c, err := Load([]string{"--pg-url", "postgres://test@localhost/test"})
	if err != nil || c.Value.ToilModelVersion != DefaultToilModelVersion || c.IsExplicit(key) ||
		!retiredToilNotice(c, env) {
		t.Fatalf("old variable should give removal guidance only: %v", err)
	}
}
