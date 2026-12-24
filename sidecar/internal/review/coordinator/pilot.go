package coordinator

import (
	"context"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
)

type Pilot = evidence.Pilot
type Planner = evidence.Planner
type KeyAttribute = evidence.KeyAttribute
type IndexAdvice = evidence.IndexAdvice

func (e *episode) pilot(ctx context.Context) (Pilot, error) {
	d := e.Discovery
	if d.Ratio < 2 {
		return Pilot{}, nil
	}
	id, err := strconv.ParseInt(d.QueryID, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != d.QueryID ||
		math.IsNaN(d.Ratio) || math.IsInf(d.Ratio, 0) || d.Calls < 10 || d.From == nil ||
		d.To == nil || d.To.Sub(*d.From) != 2*time.Hour {
		return Pilot{}, errors.New("invalid regression measurement or query identity")
	}
	if err = e.reserve(ctx, 1, 0); err != nil {
		return Pilot{}, err
	}
	return e.inspectPilot(ctx)
}
