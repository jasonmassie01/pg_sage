package api

import (
	"net/http"
	"strings"
	"testing"
)

// Parsing is stateless. Reject before any backend call, including storage.
func TestPG19ReviewHTTPAmbiguousMajor(t *testing.T) {
	for _, query := range []string{"target_major=", "target_major", "target_major=%QQ",
		"target_major=19&target_major=18"} {
		f := &fakeBrief{}
		code, body, _ := getBrief(t, briefDeps(f), "prod", query)
		if code != http.StatusBadRequest || f.builds != 0 || f.stores != 0 ||
			!strings.Contains(body, "target_major") {
			t.Errorf("brief %s: status=%d builds=%d stores=%d", query, code, f.builds, f.stores)
		}
	}
	for _, param := range []string{"target_major=18", "database=prod", "method=logical",
		"target_database=pg18"} {
		f := &fakeUpgrade{}
		query := "database=prod&target_major=19&method=pg_upgrade&target_database=pg18&" + param
		code, body := getUpgrade(t, upgradeDeps(f), query)
		if code != http.StatusBadRequest || f.calls != 0 ||
			!strings.Contains(body, strings.Split(param, "=")[0]) {
			t.Errorf("duplicate %s: status=%d calls=%d", param, code, f.calls)
		}
	}
	f := &fakeBrief{}
	code, _, _ := getBrief(t, briefDeps(f), "prod", "")
	if code != http.StatusOK || f.builds != 1 || f.stores != 1 || f.target.Major != 0 {
		t.Fatalf("omission must select automatic: code=%d, target=%+v", code, f.target)
	}
}
