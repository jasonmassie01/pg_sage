package config

import (
	"strings"
	"testing"
)

func TestPublicURL(t *testing.T) {
	for _, bad := range []string{"x", "https://", "http://x:0", "https://x:65536", "http://x#",
		"ftp://host", "https://host?", "https://name:pw@sage", "https://x/%0a",
		"https://x?secret=p", "https://x#frag", "https://x/a/../b", "https://x/a b",
		"https://x/" + strings.Repeat("a", 191)} {
		got, err := PublicURL(bad)
		if err == nil || got != "" || strings.Contains(err.Error(), "secret=p") {
			t.Errorf("accepted or reflected %q: %q %v", bad, got, err)
		}
	}
	for _, raw := range []string{"", "https://x/", "https://x/base/", "http://[::1]:1234", "https://x/" + strings.Repeat("a", 190)} {
		got, err := PublicURL(raw)
		if err != nil || got != strings.TrimSuffix(raw, "/") {
			t.Errorf("base %q: %q %v", raw, got, err)
		}
	}
}
