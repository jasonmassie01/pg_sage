package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNextConfigWritesOnlyNewFiles(t *testing.T) {
	in := writeTestConfig(t, "postgres:\n  password: "+configFixtureSecret+"\ntrust:\n  tier3_high_risk: false\n")
	dst := filepath.Join(t.TempDir(), "next.yaml")
	code, out, stderr := runConfigCLI(t, "", "validate", "--next", in, "--write", dst)
	if code != 0 || !strings.Contains(out, "trust.tier3_high_risk") || strings.Contains(out+stderr, configFixtureSecret) {
		t.Fatalf("invalid migration preview, exit %d", code)
	}
	raw, err := os.ReadFile(dst)
	if err != nil || !strings.HasPrefix(string(raw), "#") || strings.Contains(string(raw), "tier3_high_risk") {
		t.Fatal("expected cleaned file", err)
	}
	for _, path := range []string{in, dst} {
		code, _, _ := runConfigCLI(t, "", "validate", "--next", in, "--write", path)
		if code != configExitUsage {
			t.Errorf("overwriting %s returned %d", path, code)
		}
	}
}

func TestNextConfigRejectsBadSourceBeforeOpeningFile(t *testing.T) {
	in := writeTestConfig(t, "postgres:\n  password: "+configFixtureSecret+"\nmode: unrecognized\n")
	out := filepath.Join(t.TempDir(), "proposed.yaml")
	code, stdout, stderr := runConfigCLI(t, "", "validate", "--next", in, "--write", out)
	if _, err := os.Stat(out); !os.IsNotExist(err) || code != configExitProblem ||
		strings.Contains(stdout+stderr, configFixtureSecret) {
		t.Fatalf("unsafe proposal exit %d", code)
	}
}
