package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// No socket or shared state. Parsing and option validation both write to stderr.
func TestUpgradeCopyDiagnosticFailure(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--runbook=invalid"}, {"extra"}, {"--port", "0"}} {
		var out, diag bytes.Buffer
		if got := runCopy(args, &out, &diag); got != 64 || diag.Len() == 0 || out.Len() != 0 {
			t.Fatalf("invalid %q: status %d, stderr %d, stdout %d", args, got, diag.Len(), out.Len())
		}
		if got := runCopy(args, &out, copyOutputFailure{}); got != 74 || out.Len() != 0 {
			t.Errorf("lost diagnostics for %q: status %d, stdout %d", args, got, out.Len())
		}
	}
}

type copyStreamLimit struct {
	bytes.Buffer
	limit int
	fail  int
}

func (w *copyStreamLimit) Write(b []byte) (int, error) {
	if w.Len()+len(b) <= w.limit {
		return w.Buffer.Write(b)
	}
	w.fail++
	n, _ := w.Buffer.Write(b[:w.limit-w.Len()])
	return n, errors.New("report destination full")
}

func TestUpgradeCopyStreamInterrupted(t *testing.T) {
	t.Parallel()
	r := runbookOutputSample()
	r.Local.Problem = strings.Repeat("missing data ", 1400)
	for _, runbook := range []bool{false, true} {
		write := func(w *copyStreamLimit) int {
			if runbook {
				return writeRunbook(w, r, false)
			}
			return writeCopyReport(w, r.Local, false)
		}
		complete := &copyStreamLimit{limit: 1 << 20}
		if code := write(complete); code != 2 || complete.Len() < 8193 {
			t.Fatalf("control report size %d, status %d", complete.Len(), code)
		}
		for _, limit := range []int{0, 4095, 4096, 8193, complete.Len() - 1} {
			w := &copyStreamLimit{limit: limit}
			if got := write(w); got != 74 || w.fail != 1 ||
				!bytes.Equal(w.Bytes(), complete.Bytes()[:limit]) {
				t.Errorf("runbook %t: limit %d, status %d, writes after failure %d",
					runbook, limit, got, w.fail-1)
			}
		}
	}
}
