package executor

import "time"

// ApplyTimeoutFor is the executor's statement-specific deadline including
// its reporting grace. A read-only runtime without an executor uses the
// same documented defaults. Passing a statement here never executes it.
func (e *Executor) ApplyTimeoutFor(sql string) time.Duration {
	if e == nil {
		e = &Executor{}
	}
	return e.applyTimeoutFor(sql)
}
