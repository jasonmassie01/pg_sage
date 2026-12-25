package config

import (
	"strings"
	"testing"
)

// Each value belongs to a fresh Config and validation never uses a network.
func TestLogFormat(t *testing.T) {
	c := DefaultConfig()
	if c.Log.Format != "text" {
		t.Fatalf("default log.format %q", c.Log.Format)
	}
	for _, s := range []string{"text", "json", "", "xml", "JSON"} {
		c.Log.Format = s
		err := c.validateAccess()
		if s == "text" || s == "json" {
			if err != nil {
				t.Errorf("%q failed: %v", s, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "log.format") {
			t.Errorf("%q: want log.format problem, got %v", s, err)
		}
	}
}
