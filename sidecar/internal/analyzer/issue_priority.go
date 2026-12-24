package analyzer

import (
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/urgency"
)

// Keep stable category IDs, history, actor and approval bindings. Priority
// is the user-facing conclusion stored alongside those original facts.
func prioritize(all []Finding) []Finding {
	out := all[:0]
	for _, f := range all {
		switch f.Category {
		case "cache_hit_ratio", "stat_statements_pressure", "high_plan_time", "high_total_time":
			if !applyPriority(&f, time.Time{}, urgency.Ratio{Name: f.Category}) {
				continue
			}
		case "duplicate_index":
			applyPriority(&f, time.Time{}, urgency.DuplicateIndex{})
		case "missing_index", "missing_fk_index", "unused_index", "index_bloat":
			saved, _ := f.Detail["saved_ms_per_day"].(float64)
			if saved > 0 && saved < float64(math.MaxInt64)/float64(time.Millisecond) {
				applyPriority(&f, time.Time{}, urgency.MissingIndex{
					SavedPerDay: time.Duration(saved * float64(time.Millisecond))})
			} else if !applyPriority(&f, time.Time{}, urgency.Upkeep{Why: f.Title}) {
				annotatePriority(&f, urgency.Tidy, nil, "", f.Title)
			}
		default:
			if _, ok := f.Detail["urgency"]; !ok && !observedPriority(&f) {
				switch f.Severity {
				case "critical":
					annotatePriority(&f, urgency.Now, nil, "", f.Title)
				case "warning":
					annotatePriority(&f, urgency.Plan, nil, urgency.ThisWeek, f.Title)
				default:
					annotatePriority(&f, urgency.Tidy, nil, "", f.Title)
				}
			}
		}
		out = append(out, f)
	}
	return out
}

// Preserve known emergencies (for example a slot that lost WAL).
// No growth sample means that a disk deadline cannot be estimated.
func observedPriority(f *Finding) bool {
	var fact urgency.Fact
	switch f.Category {
	case "unsafe_writes":
		fact = urgency.UnsafeWrites{}
	case "cleanup_switched_off":
		fact = urgency.CleanupOff{WholeServer: f.ObjectType == "database"}
	case "inactive_slot":
		bytes, ok := f.Detail["retained_bytes"].(int64)
		if !ok || bytes < 0 || f.Severity == "critical" {
			return false
		}
		fact = urgency.Slot{Retained: bytes, Disk: urgency.Disk{Free: -1}}
	case "connection_leak":
		duration, _ := f.Detail["idle_duration"].(string)
		fact = urgency.IdleWork{Idle: parsePGInterval(duration)}
	case "wraparound_freeze":
		age, _ := f.Detail["xid_age"].(int64)
		start, _ := f.Detail["freeze_max_age"].(int64)
		multi, _ := f.Detail["mxid_age"].(int64)
		limit, _ := f.Detail["mxid_freeze_max_age"].(int64)
		if limit > 0 && multi >= limit {
			return false
		}
		fact = urgency.RowAge{Age: age, StartsAt: start, PerDay: urgency.NotMeasured()}
	default:
		return false
	}
	return applyPriority(f, time.Time{}, fact)
}

func applyPriority(f *Finding, at time.Time, fact urgency.Fact) bool {
	u, by, horizon, why := urgency.Of(urgency.Signal{At: at, Fact: fact})
	if u == urgency.None {
		return false
	}
	annotatePriority(f, u, by, horizon, why)
	return true
}

func annotatePriority(f *Finding, u urgency.Urgency, by *time.Time, horizon, why string) {
	if f.Detail == nil {
		f.Detail = map[string]any{}
	}
	if why == "" {
		why = f.Recommendation
	}
	if why == "" {
		why = "Review the recorded evidence before choosing a change."
	}
	f.Detail["urgency"] = string(u)
	f.Detail["why"] = why
	if by != nil {
		f.Detail["due_at"] = by.UTC().Format(time.RFC3339)
	}
	if horizon != "" {
		f.Detail["horizon"] = horizon
	}
	switch u {
	case urgency.Now:
		f.Severity = "critical"
	case urgency.Plan:
		f.Severity = "warning"
	case urgency.Tidy:
		f.Severity = "info"
	}
}
