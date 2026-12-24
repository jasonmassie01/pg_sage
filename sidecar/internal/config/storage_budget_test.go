package config

import (
	"math"
	"testing"
)

// Pure arithmetic over an immutable config.
func TestStorageLimit(t *testing.T) {
	for _, tc := range []struct {
		mb       int
		db, want int64
	}{
		{0, 100 << 30, 0}, {128, 0, 128 << 20}, {10240, 1 << 30, 100 << 20},
		{10240, 10 << 30, 512 << 20}, {32, 9 << 30, 32 << 20},
		{10240, math.MaxInt64, 10240 << 20}, {10240, 2000 << 20, 100 << 20},
	} {
		if got := (SelfBudgetConfig{StorageMB: tc.mb}).StorageLimit(tc.db); got != tc.want {
			t.Fatalf("limit %+v got %d", tc, got)
		}
	}
}
