package config

import "testing"

// Configuration loading is serialized. Executor integration covers live writes.
func TestPermissionValues(t *testing.T) {
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"", true}, {"watch", true}, {"ask", true}, {"act", true}, {"auto", false},
		{" ask", false}, {"ASK", false}, {"act'", false},
	} {
		c := &Config{Defaults: DefaultsConfig{Permission: tc.value}}
		if got := c.validatePermission(); (got == nil) != tc.valid {
			t.Errorf("defaults %q: %v", tc.value, got)
		}
		c.Defaults.Permission = ""
		c.Databases = []DatabaseConfig{{Name: "one", Permission: tc.value}}
		if got := c.validatePermission(); (got == nil) != tc.valid {
			t.Errorf("database %q: %v", tc.value, got)
		}
	}
}
