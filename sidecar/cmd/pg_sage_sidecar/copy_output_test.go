package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// No shared state. Tests the writer contract independent of server availability.
func TestUpgradeCopyOutput(t *testing.T) {
	for _, tc := range []struct {
		status   upgradecheck.Status
		complete bool
		want     int
	}{
		{upgradecheck.Pass, true, 0}, {upgradecheck.Unknown, false, 2},
		{upgradecheck.Block, true, 1}, {upgradecheck.Block, false, 2}, {"", false, 2},
	} {
		r := upgradecheck.CopyReport{
			Status: tc.status, Complete: tc.complete, SourceMajor: 17, TargetMajor: 19,
			Databases: []upgradecheck.CopyDatabase{{Name: "Sib\nling", Gap: "could not inspect"}},
		}
		var out bytes.Buffer
		if got := writeCopyReport(&out, r, true); got != tc.want {
			t.Errorf("json exit %d: %+v", got, tc)
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil ||
			result["source_major"] != float64(17) || result["target_major"] != float64(19) ||
			result["status"] != string(tc.status) || result["complete"] != tc.complete ||
			result["databases"] == nil || result["summary"] == "" || result["summary"] == nil {
			t.Fatalf("incomplete JSON %s: %v", out.String(), err)
		}
		out.Reset()
		if got := writeCopyReport(&out, r, false); got != tc.want ||
			!strings.Contains(out.String(), "Sib\\nling") || !strings.Contains(out.String(), "could not inspect") {
			t.Errorf("text exit %d: %s", got, out.String())
		}
		if got := writeCopyReport(copyOutputFailure{}, r, true); got != 74 {
			t.Fatalf("broken writer returned %d", got)
		}
	}
}

type copyOutputFailure struct{}

func (copyOutputFailure) Write([]byte) (int, error) { return 0, errors.New("fixture unavailable") }
