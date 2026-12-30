package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// No shared or mutable state. The same advice must survive either output mode.
func TestUpgradeCopyRehearsal(t *testing.T) {
	t.Parallel()
	const fixture = `{"complete":true,"required":2,"status":"pass",
 "rehearsal_checks":["Time analytical queries.","Compare TOAST defaults.","Time parallel VACUUM."]}`
	var r upgradecheck.CopyReport
	if err := json.Unmarshal([]byte(fixture), &r); err != nil {
		t.Fatal(err)
	}
	for _, asJSON := range []bool{true, false} {
		var buf bytes.Buffer
		if exit := writeCopyReport(&buf, r, asJSON); exit != 0 {
			t.Errorf("advice became a blocker: %d", exit)
		}
		for _, term := range []string{"Time analytical", "Compare TOAST", "Time parallel"} {
			if strings.Count(buf.String(), term) != 1 {
				t.Errorf("wrong number of %q in %s", term, buf.String())
			}
		}
	}
}
