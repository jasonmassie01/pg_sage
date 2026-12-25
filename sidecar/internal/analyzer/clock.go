package analyzer

import "time"

// WithCycleInterval selects one database's schedule before Run starts.
// All other rule settings continue to come from the live configuration.
func (a *Analyzer) WithCycleInterval(d time.Duration) {
	a.cycleInterval = d
}

func (a *Analyzer) interval() time.Duration {
	if v := a.monitoring.Current(nil); v != nil {
		return v.Analyzer.Interval()
	}
	if a.cycleInterval > 0 {
		return a.cycleInterval
	}
	return a.cfg.Analyzer.Interval()
}

// LastSuccess is zero until a cycle finishes without an error. Fleet
// status refreshes and failed cycles are not evidence of a fresh review.
func (a *Analyzer) LastSuccess() time.Time {
	if a == nil {
		return time.Time{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastSuccess
}

func (a *Analyzer) noteCycle(at time.Time, err error) {
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at.After(a.lastSuccess) {
		a.lastSuccess = at
	}
}
