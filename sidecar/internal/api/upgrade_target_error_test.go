package api

import (
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// The real target checks and exact error chain run in the current-major DB tests.
// An incomplete result must not become a successful response at the API boundary.
func TestBriefNeedsTargetValidation(t *testing.T) {
	t.Parallel()
	f := &fakeBrief{buildErr: &upgradecheck.AtTargetError{
		Database: "prod",
		Version:  upgradecheck.BriefVersion{Major: 19},
	}}
	code, _, header := getBrief(t, briefDeps(f), "prod", "")
	if code != http.StatusServiceUnavailable || header.Get("Retry-After") != "5" ||
		f.builds != 1 || f.stores != 0 {
		t.Fatalf("unverified target: HTTP %d, retry %q, builds %d, stores %d",
			code, header.Get("Retry-After"), f.builds, f.stores)
	}
}
