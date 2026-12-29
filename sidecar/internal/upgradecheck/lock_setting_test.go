package upgradecheck

import (
	"fmt"
	"strings"
	"testing"
)

const observedLockGUC = "max_locks_per_transaction"

func observedLockRow(source, value string) Row {
	return Row{"name": observedLockGUC, "setting": value, "source": source, "object": "server"}
}

func checkLockWarning(t *testing.T, c Check) {
	t.Helper()
	if !strings.Contains(strings.ToLower(c.Title), "lock") ||
		!strings.Contains(c.Reason, observedLockGUC) ||
		!strings.Contains(c.Reason, "19") || !strings.Contains(c.Reason, "rehears") {
		t.Fatalf("missing lock advice: title=%q reason=%q", c.Title, c.Reason)
	}
	for _, bad := range []string{"remove or replace " + observedLockGUC, "double the",
		"double max_locks", "set max_locks_per_transaction to", ", " + observedLockGUC + " at"} {
		if strings.Contains(strings.ToLower(c.Reason), bad) {
			t.Errorf("unsuitable remedy %q in %q", bad, c.Reason)
		}
	}
}

func TestLockSettingExplicit(t *testing.T) {
	for _, input := range []struct{ label, src, value string }{
		{"redacted", "configuration file", ""},
		{"old default", "command line", "64"},
		{"higher", "command line", "512"},
	} {
		t.Run(input.label, func(t *testing.T) {
			t.Parallel()
			r := observedLockRow(input.src, input.value)
			c := Check{ID: "U6", Total: 1, Status: Pass}
			target := Target{Major: 19, Method: PGUpgrade, Provider: "self-managed"}
			settingVerdict(&c, target, nil, []Row{r})
			if c.Status != Warn || len(c.Rows) != 1 || c.Total != 1 || c.Incomplete {
				t.Fatalf("expected a single complete advisory, got %+v", c)
			}
			row := c.Rows[0]
			value, ok := row["setting"]
			if !ok || value != input.value || row["source"] != input.src || row["change"] == "" ||
				row["object"] != "server" || row["name"] != observedLockGUC {
				t.Errorf("lost setting evidence: %+v", row)
			}
			if strings.Contains(c.Reason, "startup") || strings.Contains(c.Reason, "incompatible") {
				t.Errorf("valid lock override described as incompatible: %q", c.Reason)
			}
			checkLockWarning(t, c)
		})
	}
}

func TestLockSettingMixed(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"role", "database", "routine", "configuration file"} {
		t.Run(source, func(t *testing.T) {
			old := "escape_string_warning"
			roles := []Row{{"name": old, "source": source, "object": "sample", "setting": "on"}}
			files := []Row{observedLockRow("configuration file", "")}
			c := Check{ID: "U6", Total: 2, Status: Pass}
			target := Target{Major: 19, Method: PGUpgrade}
			settingVerdict(&c, target, map[string]string{old: "Reset before upgrading."}, roles, files)
			stored := source != "configuration file"
			if (c.Status == Block) != stored || (!stored && c.Status != Warn) ||
				strings.Contains(c.Reason, "prevent startup") == stored ||
				strings.Contains(c.Reason, "during restore") != stored {
				t.Errorf("wrong source severity: %+v", c)
			}
			if len(c.Rows) != 2 || c.Total != 2 || c.Rows[0]["name"] != old ||
				c.Rows[1]["name"] != observedLockGUC || c.Rows[1]["change"] == "" ||
				!strings.Contains(c.Reason, old+" at the listed sources") {
				t.Errorf("lost or conflated evidence: %+v", c)
			}
			checkLockWarning(t, c)
		})
	}
}

func TestLockSettingPartial(t *testing.T) {
	t.Parallel()
	c := Check{ID: "U6", Total: 2, Status: Pass}
	c.gap("Routine defaults unavailable.", nil)
	files := []Row{observedLockRow("configuration file", "")}
	active := []Row{observedLockRow("configuration file", "64"), observedLockRow("command line", "96")}
	effective := effectiveRisks(active, files, true, &c)
	settingVerdict(&c, Target{Major: 19, Method: PGUpgrade}, nil, nil, nil, files, effective)
	if !c.Incomplete || !strings.Contains(c.Reason, "Routine defaults unavailable.") ||
		c.Status != Warn || len(c.Rows) != 2 || c.Total != 2 || c.Rows[0]["setting"] != "" ||
		c.Rows[1]["setting"] != "96" || strings.Count(c.Reason, observedLockGUC) != 1 {
		t.Errorf("file, command or incomplete marker lost: %+v", c)
	}
	checkLockWarning(t, c)
}

func TestLockSettingBound(t *testing.T) {
	t.Parallel()
	roles := make([]Row, MaxRows)
	for n := range roles {
		roles[n] = Row{"name": stringMode, "setting": "off", "source": "role",
			"object": fmt.Sprintf("test%d", n)}
	}
	files := []Row{observedLockRow("configuration file", "")}
	c := Check{ID: "U6", Total: MaxRows + 1, Status: Pass}
	settingVerdict(&c, Target{Major: 19, Method: PGUpgrade}, map[string]string{stringMode: "Reset."},
		roles, nil, files)
	if c.Total != MaxRows+1 || len(c.Rows) != MaxRows || c.Status != Block ||
		c.Rows[1]["name"] != observedLockGUC || c.Rows[1]["change"] == "" ||
		strings.Contains(c.Reason, "prevent startup") || !strings.Contains(c.Reason, stringMode) {
		t.Errorf("bounded evidence disagrees, status=%s, total=%d, reason=%q",
			c.Status, c.Total, c.Reason)
	}
	checkLockWarning(t, c)
}
