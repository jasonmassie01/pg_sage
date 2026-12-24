package config_test

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

// File loading uses process-wide environment settings. Serialize these probes.
func TestDailyTokensFileAndOverrideHaveTheSameContract(t *testing.T) {
	const key = "llm.daily_tokens"
	s, ok := config.LookupKey(key)
	if !ok || !s.Overridable || !s.Integer || s.Min != 0 || s.Max != 50_000_000 {
		t.Fatalf("daily limit metadata = %+v, found %t", s, ok)
	}
	for _, v := range []string{"-1", "1", "49999", "50000001", "1073741824"} {
		checkParity(t, s, v, false, false)
	}
	for _, v := range []string{"0", "50000", "500000", "50000000"} {
		checkParity(t, s, v, true, true)
	}
	for _, v := range []string{"", "50000.1", "none", "999999999999999999999"} {
		err := store.ValidateConfigOverride(key, v)
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("invalid daily limit %q got %v, want a named error", v, err)
		}
	}
}

func TestConcurrentDailyLimitOverrides(t *testing.T) {
	for _, v := range []string{"0", "49999", "50000", "50000000", "50000001"} {
		t.Run(v, func(t *testing.T) {
			t.Parallel()
			err := store.ValidateConfigOverride("llm.daily_tokens", v)
			wantError := v == "49999" || v == "50000001"
			if (err != nil) != wantError {
				t.Fatalf("daily limit %s error = %v, want rejection %t", v, err, wantError)
			}
		})
	}
}
