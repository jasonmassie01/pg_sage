package upgradecheck

import (
	"strings"
	"testing"
)

// The active setting can outlive its entry in the server files. Neither
// a removed entry nor a failed file read tells us what the next start will use.
func TestLockSettingFileGap(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		out := Check{ID: "U6", Status: Pass}
		if hidden {
			out.gap("Server files unavailable.", nil)
		}
		active := []Row{observedLockRow("configuration file", "64")}
		evidence := effectiveRisks(active, nil, true, &out)
		out.Total = len(evidence)
		settingVerdict(&out, Target{Major: 19, Method: PGUpgrade}, nil, nil, nil, nil, evidence)
		if out.Status != Warn || out.Total != 1 || !out.Incomplete ||
			len(out.Rows) != 1 || out.Rows[0]["source"] != "configuration file" ||
			out.Rows[0]["object"] != "server" || out.Rows[0]["setting"] != "" ||
			!strings.Contains(out.Reason, "active") || !strings.Contains(out.Reason, "file") ||
			hidden != strings.Contains(out.Reason, "Server files unavailable.") {
			t.Errorf("active file setting lost its uncertainty, hidden=%t: %+v", hidden, out)
		}
		checkLockWarning(t, out)
	}
}
