package envbind

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/clone"
)

// Pure label evaluation has no shared state. The live tests below exercise
// concurrent reconciliation, retention of an open finding and restoration.
func TestGuidanceNoLabelConflict(t *testing.T) {
	in := evalInput{Live: devID,
		Peers: []Peer{{DatabaseID: "private-peer", Identity: devID, Label: EnvDev}}}
	ev := evaluate(in)
	if ev.Effective != EnvProd || ev.Verified || !ev.Critical || len(ev.Conflicts) != 1 ||
		!slices.Contains(ev.Reasons, ReasonDefaultProd) ||
		!slices.Contains(ev.Reasons, ReasonTwoLabels) {
		t.Fatalf("an unlabelled conflict must explain both causes, got %v", ev.Reasons)
	}
	in.Peers[0].Label = EnvProd
	if ev = evaluate(in); ev.Critical || !slices.Equal(ev.Reasons, []string{ReasonDefaultProd}) {
		t.Fatalf("invented conflict %v", ev.Reasons)
	}
}

func TestGuidanceRefusedLabels(t *testing.T) {
	live := Identity{SystemIdentifier: "private-system", DBOID: 41,
		Target: "private-target", ProviderRef: "dle:private-a"}
	peer := []Peer{{DatabaseID: "private-peer", Identity: live, Label: EnvProd}}
	mismatch := &clone.Receipt{Adapter: "dle", Ref: "private-b"}
	for _, tc := range []struct {
		env           Env
		id            Identity
		peers         []Peer
		receipt       *clone.Receipt
		reason, cause string
	}{
		{EnvDev, Identity{}, nil, nil, ReasonUnverifiable, "connection target"},
		{EnvBranch, live, nil, nil, ReasonReceiptMissing, "no active"},
		{EnvBranch, live, nil, mismatch, ReasonReceiptMismatch, "different resource"},
		{EnvStage, live, peer, nil, ReasonTwoLabels, "conflicting"},
	} {
		err := checkLabel(tc.env, tc.id, tc.peers, tc.receipt)
		var refusal *RefusedError
		if !errors.As(err, &refusal) || refusal.Reason != tc.reason || refusal.Fix == "" {
			t.Errorf("expected actionable typed refusal %s", tc.reason)
			continue
		}
		if !strings.Contains(strings.ToLower(refusal.Detail), tc.cause) {
			t.Errorf("missing specific %s explanation for %s", tc.cause, tc.reason)
		}
		safeNotice(t, refusal.Error()+" "+refusal.Fix)
	}
	if err := checkLabel(EnvProd, live, peer, nil); err != nil {
		t.Errorf("narrowing to production was refused")
	}
}

func safeNotice(t *testing.T, message string) {
	t.Helper()
	for _, raw := range []string{"private", "127.0.0.1", "@example", "://", "grant execute",
		"label it dev", "set its label", "raise the", "env_ceiling", `"live"`, `"snapshot"`} {
		if strings.Contains(strings.ToLower(message), raw) {
			t.Errorf("reference to a private input or ineffective remedy %q", raw)
		}
	}
}
