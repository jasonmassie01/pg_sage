package ask

import (
	"github.com/pg-sage/sidecar/internal/agentloop"
	"testing"
)

// Keep exact observations, including unhealthy ones. Facts from unrelated
// tables cannot justify a statement about the cited table.
func TestContradictsTypedEvidence(t *testing.T) {
	facts := []agentloop.Evidence{{Text: `{"table":"public.orders","n_live_tup":1000000,
 "n_dead_tup":480000,"last_autovacuum":null,"last_vacuum":null,
 "idx_scan":0,"status":"open","backup_state":"unknown"}`}}
	for _, claim := range []string{"public.orders is healthy and needs no vacuum.",
		"public.orders has 1000000 dead rows.", "orders was vacuumed recently",
		"This index is used.", "Backups are fine.", "orders has 480,000 live rows."} {
		if reason, bad := Contradicts(claim, facts); !bad || reason != "contradicts_evidence" {
			t.Errorf("contradiction accepted %q", claim)
		}
	}
	for _, claim := range []string{"public.orders has 480000 dead rows.",
		"orders has 1,000,000 live rows.", "The index is unused.", "Check the last backup.",
		"orders is not healthy."} {
		if why, bad := Contradicts(claim, facts); bad {
			t.Errorf("%q: %s", claim, why)
		}
	}
	facts[0].Text = "idx_scan=7"
	if _, bad := Contradicts("The index is unused.", facts); !bad {
		t.Error("ignored scan count")
	}
	if _, bad := Contradicts("Unrelated", nil); bad {
		t.Error("absent facts")
	}
}

func TestAskOnlyContradictionsStayUnobserved(t *testing.T) {
	r := agentloop.Result{Transcript: agentloop.Transcript{Stop: agentloop.StopFinal},
		Claims: []agentloop.Claim{{Text: "orders has 200 dead rows.", Aliases: []string{"E1"}}},
		Evidence: map[string]agentloop.Evidence{"E1": {ID: "table:orders",
			Text: "n_live_tup=200 n_dead_tup=91"}}}
	a := compose("shop", r, nil)
	if a.Status != StatusNotObserved || len(a.Statements) != 0 || len(a.Dropped) != 1 ||
		a.Dropped[0].Reason != "contradicts_evidence" {
		t.Fatalf("got %+v", a)
	}
}
