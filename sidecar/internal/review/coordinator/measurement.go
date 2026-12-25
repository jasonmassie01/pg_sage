package coordinator

import (
	"log/slog"

	"github.com/pg-sage/sidecar/internal/review/gen/capacity"
	"github.com/pg-sage/sidecar/internal/review/gen/indexes"
	"github.com/pg-sage/sidecar/internal/review/plan"
)

type reviewMeasurements struct {
	indexes   indexes.Measurer
	forecasts *capacity.ForecastLog
	ladder    plan.Ladder
}

// A generator measures the effect of hiding an existing set. The proposal
// ladder predicts adding an index. Neither grants authority to make a change.
func (e *episode) measurements() reviewMeasurements {
	warn := func(_, _ string, _ ...any) {
		// Driver diagnostics can include SQL or identifiers.
		slog.Warn("review could not check HypoPG availability")
	}
	return reviewMeasurements{
		indexes:   indexes.NewHypoPGMeasurer(e.Pool, warn),
		forecasts: capacity.NewForecastLog(e.Pool),
		ladder:    plan.NewHypoPGLadder(e.Pool, warn),
	}
}
