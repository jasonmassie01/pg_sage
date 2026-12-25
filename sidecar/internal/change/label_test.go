package change

import "testing"

// There is no database or concurrent state in the lifecycle vocabulary.
func TestLifecycleNamesTheEffectSeparatelyFromTheRun(t *testing.T) {
	for _, tc := range []struct{ outcome, verdict, want string }{
		{"success", "pending", "Done, checking that it helps"},
		{"success", "neutral", "Done, no clear effect"},
		{"success", "improved", "Done, it helped"},
		{"success", "regressed", "Needs a look"},
		{"success", "", "Done, cannot be measured"},
		{"rolled_back", "improved", "Undone"},
		{"failed", "improved", "Did not run"},
		{"unknown", "", "Needs a look"},
		{"", "", "Needs a look"},
	} {
		if got := FromAction(tc.outcome, tc.verdict); got.Label != tc.want {
			t.Fatalf("%s/%s got %q, want %q", tc.outcome, tc.verdict, got.Label, tc.want)
		}
	}
	if info := FromQueue("failed", false); info.Label != "Did not run" || info.Run != "failed" {
		t.Fatal("the operator still needs the failure reason", info)
	}
}
