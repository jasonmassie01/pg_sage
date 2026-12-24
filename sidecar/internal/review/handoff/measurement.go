package handoff

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Comparison attributes the change in total execution time to two arithmetic
// components. Neither is an estimate of achievable savings or elapsed wall time.
type Comparison struct {
	QueryID        string    `json:"query_id"`
	From           time.Time `json:"from"`
	To             time.Time `json:"to"`
	PriorCalls     string    `json:"prior_calls"`
	RecentCalls    string    `json:"recent_calls"`
	PriorMS        float64   `json:"prior_ms"`
	RecentMS       float64   `json:"recent_ms"`
	Ratio          float64   `json:"ratio"`
	Doubled        bool      `json:"doubled"`
	TimeChangeMS   float64   `json:"time_change_ms"`
	VolumeChangeMS float64   `json:"volume_change_ms"`
	Check          string    `json:"check"`
}

func decimal(n int64) string { return strconv.FormatInt(n, 10) }

func validWindow(d coordinator.Discovery, now time.Time) bool {
	id, err := strconv.ParseInt(d.QueryID, 10, 64)
	return err == nil && id != 0 && decimal(id) == d.QueryID &&
		d.Source == "sage.query_rollup_hourly" && d.From != nil && d.To != nil &&
		!d.From.IsZero() && d.From.Equal(d.From.Truncate(time.Hour)) &&
		d.To.Sub(*d.From) == 2*time.Hour && !d.To.After(now)
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

func compare(d coordinator.Discovery, now time.Time) (*Comparison, string) {
	const need = "Need two adjacent completed UTC hours, each with 10 or more calls and no reset."
	switch {
	case !validWindow(d, now):
		return nil, need
	case d.PriorCalls > 0 && d.PriorCalls < 10:
		return nil, fmt.Sprintf("The prior hour has %d calls. Each hour needs at least 10.",
			d.PriorCalls)
	case d.Calls > 0 && d.Calls < 10:
		return nil, fmt.Sprintf("The recent hour has %d calls. Each hour needs at least 10.",
			d.Calls)
	case d.PriorCalls < 10 || d.Calls < 10:
		return nil, need
	case d.PriorPairs < 1 || d.RecentPairs < 1:
		return nil, "No usable sample pair in at least one hour. Check snapshots and resets."
	case d.RecentExecMS == nil || !finite(*d.RecentExecMS) || *d.RecentExecMS < 0 ||
		!finite(d.PriorExecMS) || d.PriorExecMS <= 0:
		return nil, "Need a positive prior duration and a measured recent duration."
	}
	prior := d.PriorExecMS / float64(d.PriorCalls)
	recent := *d.RecentExecMS / float64(d.Calls)
	ratio := recent / prior
	atVolume := prior * float64(d.Calls)
	if !finite(ratio) || !finite(atVolume) || !finite(d.Ratio) || d.Ratio < 0 ||
		math.Abs(ratio-d.Ratio) > 1e-10*ratio || (ratio >= 2) != (d.Ratio >= 2) {
		return nil, "The saved comparison is inconsistent. Refresh the evidence."
	}
	return &Comparison{
		QueryID: d.QueryID, From: d.From.UTC(), To: d.To.UTC(), PriorCalls: decimal(d.PriorCalls),
		RecentCalls: decimal(d.Calls), PriorMS: prior, RecentMS: recent,
		Ratio: ratio, Doubled: ratio >= 2,
		TimeChangeMS: *d.RecentExecMS - atVolume, VolumeChangeMS: atVolume - d.PriorExecMS,
		Check: nextCheck(d),
	}, ""
}

func nextCheck(d coordinator.Discovery) string {
	c := d.Contrast
	if c != nil {
		if tip := mixCheck(c, d); tip != "" {
			return tip
		}
		if c.Plan == "changed" {
			return "The recorded plan changed. Compare both plans with the same inputs."
		}
		if c.PriorTemp >= 0 && c.RecentTemp > 0 {
			a, b := rates(c.PriorTemp, c.RecentTemp, d)
			if a == 0 || b >= 2*a {
				return fmt.Sprintf("More temporary blocks written per call (%.3g → %.3g). "+
					"Check sorts and hashes for spills.", a, b)
			}
		}
		if c.PriorReads >= 0 && c.RecentReads > 0 {
			a, b := rates(c.PriorReads, c.RecentReads, d)
			if a == 0 || b >= 2*a {
				return fmt.Sprintf("Shared reads per call rose (%.3g → %.3g). "+
					"Check cache pressure and scan size.", a, b)
			}
		}
	}
	return "Compare inputs, plan choices and lock contention under a similar load."
}

func rates(a, b int64, d coordinator.Discovery) (float64, float64) {
	return float64(a) / float64(d.PriorCalls), float64(b) / float64(d.Calls)
}

func mixCheck(c *coordinator.Contrast, d coordinator.Discovery) string {
	if c.PriorRows < 0 || c.RecentRows < 0 {
		return ""
	}
	a, b := rates(c.PriorRows, c.RecentRows, d)
	if a == b || a < 2*b && b < 2*a {
		return ""
	}
	return fmt.Sprintf("Different rows per call (%.3g → %.3g). "+
		"Compare similar input sizes before blaming the plan.", a, b)
}
