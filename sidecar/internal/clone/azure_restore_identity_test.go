package clone_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

// The original process may have stopped after a successful merge, before
// rechecking the server. A new process must use the creation time from ARM.
func TestAzureRestoreTagReplacementSurvivesRestart(t *testing.T) {
	for _, problem := range []string{"", "replaced"} {
		t.Run("created_"+problem, func(t *testing.T) {
			t.Parallel()
			arm, provider := inheritARM(t, problem)
			c, err := provider.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
			if problem == "" && (err != nil || c.ID != azName || c.DSN == "") {
				t.Fatalf("missing restored server %q: %v", c.ID, err)
			}
			if problem != "" && (!errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "") {
				t.Fatalf("replacement should leave an unresolved receipt: %v", err)
			}
			if arm.patches != 1 || !arm.f.exists(azName) {
				t.Fatal("expected a single metadata merge")
			}
			checkAzureReopened(t, arm, problem == "")
		})
	}
}

func checkAzureReopened(t *testing.T, arm *inheritedTagARM, owned bool) {
	t.Helper()
	next := newAzureProvider(t, "", func(cfg *clone.AzureRestoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: arm}
	})
	id, found, findErr := next.FindByName(t.Context(), azName)
	deleteErr := next.Destroy(t.Context(), clone.Clone{ID: azName})
	if !arm.f.exists(azServer) || arm.patches != 1 {
		t.Fatal("unexpected source or tag mutation")
	}
	if owned {
		if !found || id != azName || findErr != nil || deleteErr != nil || arm.f.exists(azName) {
			t.Fatalf("unmodified restore: %q %t %v %v", id, found, findErr, deleteErr)
		}
	} else if found || id != "" || !errors.Is(findErr, clone.ErrCloneLeftBehind) ||
		!errors.Is(deleteErr, clone.ErrInvalidAzureRestoreConfig) || !arm.f.exists(azName) ||
		len(arm.f.mutating()) != 1 {
		t.Fatalf("replacement cannot be claimed or deleted: %q %t %v %v", id, found, findErr, deleteErr)
	}
}

func TestAzureRestoreTagBindingRejectsUncertainIdentity(t *testing.T) {
	const key = "pg-sage-created-at"
	stamp := azNow.UTC().Format(time.RFC3339Nano)
	for _, tc := range []struct{ name, problem, key, value string }{
		{"no creation time", "unknown age", key, stamp},
		{"empty", "", key, ""},
		{"malformed", "", key, azUntrustedTag},
		{"different", "", key, azNow.Add(time.Nanosecond).UTC().Format(time.RFC3339Nano)},
		{"wrong case", "", strings.ToUpper(key), stamp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arm, p := inheritARM(t, tc.problem)
			arm.f.put1(fakeAZServer{Name: azName, State: "Ready", Tags: map[string]string{
				clone.AzureReceiptTag: azName, tc.key: tc.value,
			}})
			id, found, err := p.FindByName(t.Context(), azName)
			del := p.Destroy(t.Context(), clone.Clone{ID: azName})
			if found || id != "" || !errors.Is(err, clone.ErrCloneLeftBehind) ||
				!errors.Is(del, clone.ErrInvalidAzureRestoreConfig) || len(arm.f.mutating()) != 0 ||
				strings.Contains(err.Error(), azUntrustedTag) || strings.Contains(del.Error(), azUntrustedTag) {
				t.Fatalf("ambiguous ownership: %q %t %v %v", id, found, err, del)
			}
		})
	}
}

func TestAzureRestoreTagBindingReservedOnSource(t *testing.T) {
	arm, p := inheritARM(t, "")
	arm.f.edit(azServer, func(s *fakeAZServer) { s.Tags["PG-SAGE-CREATED-AT"] = azUntrustedTag })
	c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
	if !errors.Is(err, clone.ErrInvalidAzureRestoreConfig) || c.ID != "" || c.DSN != "" ||
		len(arm.f.mutating()) != 0 || strings.Contains(err.Error(), azUntrustedTag) {
		t.Fatalf("reserved source tag must stop creation before PUT: %v", err)
	}
}

// The control plane can omit systemData during deletion. Pending is still
// visible until a 404. No variant in this test permits a new DELETE.
func TestAzureRestoreTagDroppingWithoutCreationTime(t *testing.T) {
	stamp := azNow.UTC().Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name, state, problem, tag, receipt string
		pending                            bool
	}{
		{"pending", "Dropping", "unknown age", stamp, azName, true},
		{"ready", "Ready", "unknown age", stamp, azName, false},
		{"updating", "Updating", "unknown age", stamp, azName, false},
		{"other receipt", "Dropping", "unknown age", stamp, "other", false},
		{"bad stamp", "Dropping", "unknown age", "bad", azName, false},
		{"zero stamp", "Dropping", "unknown age", "0001-01-01T00:00:00Z", azName, false},
		{"conflict", "Dropping", "future", stamp, azName, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arm, p := inheritARM(t, tc.problem)
			arm.f.put1(fakeAZServer{Name: azName, State: tc.state, Tags: map[string]string{
				clone.AzureReceiptTag: tc.receipt, clone.AzureCreatedAtTag: tc.tag,
			}})
			id, found, err := p.FindByName(t.Context(), azName)
			del := p.Destroy(t.Context(), clone.Clone{ID: azName})
			if len(arm.f.mutating()) != 0 || !arm.f.exists(azName) {
				t.Fatal("pending or unverified delete must not mutate the server")
			}
			if tc.pending {
				if id != azName || !found || err != nil || del != nil {
					t.Fatalf("pending deletion: %q %t %v %v", id, found, err, del)
				}
			} else if found || id != "" || !errors.Is(err, clone.ErrCloneLeftBehind) ||
				!errors.Is(del, clone.ErrInvalidAzureRestoreConfig) {
				t.Fatalf("invalid deletion: %q %t %v %v", id, found, err, del)
			}
		})
	}
}
