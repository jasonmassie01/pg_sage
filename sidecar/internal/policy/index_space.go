package policy

import (
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

// IndexSpace comes from the executor's own catalog and host telemetry.
// The request and its evidence have no authority to supply these numbers.
type IndexSpace struct {
	State       permission.Space
	Bytes       int64 // -1 is unavailable, including expression keys without an estimate
	Source      string
	Free, Total float64
	SampledAt   time.Time
}

func chargeStorage(spent int64, space *IndexSpace) int64 {
	if space == nil {
		return spent
	}
	if space.Bytes < 0 || spent < 0 || math.MaxInt64-spent < space.Bytes {
		return math.MaxInt64
	}
	return spent + space.Bytes
}
