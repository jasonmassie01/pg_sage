package discovery

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

// Real discovered rows have distinct durable IDs. Name derivation is stateless.
func TestReservedAliasDiscovery(t *testing.T) {
	seen := map[string]bool{}
	var id int64
	for _, source := range []string{"all", "first", "observed", strings.Repeat("x", 63)} {
		for _, physical := range []string{"all", ".", "..", "a b", "a_b", "café"} {
			id++
			r := store.DiscoveredRow{ID: id, DBName: physical, Source: source}
			got := MemberName(r)
			if got != MemberName(r) || seen[got] || config.ValidateDatabaseName(got) != nil {
				t.Errorf("source %s physical %q got unusable alias %q", source, physical, got)
			}
			seen[got] = true
		}
	}
}
