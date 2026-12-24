package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Serial because Load reads the process environment. Listener tests start the real server.
func TestAPIAddressPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "start.yaml")
	if err := os.WriteFile(path, []byte("api:\n  listen_addr: 127.0.0.1:9998\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ env, flag, want string }{
		{"", "", "127.0.0.1:9998"}, {":9555", "", ":9555"},
		{"127.0.0.1:9999", ":8888", ":8888"},
	} {
		t.Setenv("SAGE_API_ADDR", tc.env)
		args := []string{"--config", path}
		if tc.flag != "" {
			args = append(args, "--api-addr", tc.flag)
		}
		c, err := Load(args)
		if err != nil || c.API.ListenAddr != tc.want {
			t.Fatalf("%v: want %s, got %v %v", tc, tc.want, c, err)
		}
	}
	for _, bad := range []string{"missingport", ":65536", "host:-1"} {
		t.Setenv("SAGE_API_ADDR", bad)
		if _, err := Load(nil); err == nil || !strings.Contains(err.Error(), "SAGE_API_ADDR") {
			t.Errorf("env %q: %v", bad, err)
		}
	}
}

func TestLoadRejectsUnconsumedArguments(t *testing.T) {
	for _, args := range [][]string{{"start"}, {"--pg-host", "db", "private-value"}, {"--", "extra"}} {
		if _, err := Load(args); !errors.Is(err, ErrUsage) ||
			strings.Contains(err.Error(), "private-value") {
			t.Errorf("leftover args: %v", err)
		}
	}
}
