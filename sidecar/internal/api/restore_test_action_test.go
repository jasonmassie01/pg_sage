package api

import (
	"github.com/pg-sage/sidecar/internal/drill"
	"net/http/httptest"
	"strings"
	"testing"
)

// Scheduling concurrency is covered in drill/start_now_test.go. Here a paid restore
// must carry the code and visible estimate through to the human confirmation.
func TestRestoreTestErrorReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{drill.ErrBusy, "too_many_running"}, {drill.ErrRunning, "already_running"},
		{drill.ErrDisabled, "not_configured"}, {ErrRestoreCost, "costs_money"},
		{ErrRestoreStopped, "emergency_stop"},
	} {
		rec := httptest.NewRecorder()
		restoreProblem(rec, tc.err, "$10")
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), tc.code) ||
			tc.err == ErrRestoreCost && !strings.Contains(rec.Body.String(), "$10") {
			t.Errorf("error %v returned %d %s", tc.err, rec.Code, rec.Body.String())
		}
	}
}
