package evidence

import (
	"encoding/json"
	"strconv"

	"github.com/pg-sage/sidecar/internal/optimizer"
)

// Planner describes the optimizer's earlier workload estimate. It confers no permission
// and is never used to compute a watch verdict or an observed time saving.
type Planner struct {
	Revision         string  `json:"revision"`
	State            string  `json:"state"`
	Planned          int32   `json:"planned"`
	Missed           int32   `json:"missed"`
	CostReductionPct float64 `json:"cost_reduction_pct,omitempty"`
	SizeBytes        string  `json:"size_bytes,omitempty"`
}

const plannerRefusal = "The planner evidence rejected this index or was inconsistent."

func (p Pilot) PlannerRefused() bool {
	return p.Status == "observe" && p.Decision == plannerRefusal
}

// Select only bounded scalar evidence. Preserve absent legacy fields separately from
// explicit JSON nulls. Never read a stored reason or workload query list into Go.
const plannerStudy = `
 CROSS JOIN LATERAL (
  SELECT coalesce(jsonb_object_agg(k,v),'{}'::jsonb) AS doc FROM (VALUES
   ('verdict',i.detail->'what_if_verdict'),
   ('validated',i.detail->'hypopg_validated'),
   ('planned',i.detail->'what_if_measured'),
   ('pct',i.detail->'estimated_improvement_pct'),
   ('size',i.detail->'estimated_size_bytes'),
   ('missed',CASE WHEN NOT i.detail?'what_if_unplanned_queryids' THEN '0'::jsonb
    WHEN jsonb_typeof(i.detail->'what_if_unplanned_queryids')='array'
    THEN to_jsonb(jsonb_array_length(i.detail->'what_if_unplanned_queryids'))
    ELSE '-1'::jsonb END)
  ) item(k,v) WHERE v IS NOT NULL
 ) study`

type study struct {
	Verdict   *string
	Validated bool
	Planned   int32
	Missed    int32
	Pct       *float64
	Size      int64
}

func readPlanner(raw []byte) *Planner {
	var fields map[string]json.RawMessage
	if len(raw) > 512 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil
	}
	for _, v := range fields {
		if string(v) == "null" {
			return nil
		}
	}
	var s study
	if json.Unmarshal(raw, &s) != nil || s.Planned < 0 || s.Missed < 0 || s.Size < 0 {
		return nil
	}
	p := &Planner{State: optimizer.WhatIfUnverified, Planned: s.Planned, Missed: s.Missed}
	if s.Verdict == nil || *s.Verdict == optimizer.WhatIfUnverified && !s.Validated {
		return p
	}
	if *s.Verdict != optimizer.WhatIfVerified || !s.Validated || s.Planned == 0 ||
		s.Missed != 0 || s.Size == 0 || s.Pct == nil || *s.Pct <= 0 || *s.Pct > 100 {
		return nil
	}
	p.State = optimizer.WhatIfVerified
	p.CostReductionPct = *s.Pct
	p.SizeBytes = strconv.FormatInt(s.Size, 10)
	return p
}
