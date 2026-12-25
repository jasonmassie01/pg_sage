package config

import "testing"

func TestMigrationReadOnlyDefaultsKeepExplicitFalse(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.SchemaLint.Enabled || !cfg.Migration.Enabled || !cfg.Migration.ActivityPolling ||
		!cfg.Migration.LogDetection || cfg.Migration.PollIntervalSeconds != 5 {
		t.Fatal(cfg.Migration)
	}
	t.Setenv("SAGE_MIGRATION_ACTIVITY_POLLING", "false")
	if err := overlayEnv(cfg); err != nil || cfg.Migration.ActivityPolling || !cfg.Migration.Enabled {
		t.Fatal(cfg.Migration, err)
	}
	t.Setenv("SAGE_MIGRATION_ACTIVITY_POLLING", "maybe")
	if err := overlayEnv(cfg); err == nil {
		t.Fatal("invalid override accepted")
	}
}
