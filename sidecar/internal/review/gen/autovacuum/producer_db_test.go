//go:build integration

package autovacuum

import (
	"testing"

	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Cases share no mutable inputs. Concurrent consumers exercise the same immutable renderers.

func TestProducerApplyBothThresholdsThenRestore(t *testing.T) {
	db := proof.Fixture(t, "CREATE TABLE public.orders(id int)")
	cs, _ := generate(t, packOf(t, stockSettings(), orders()))
	if len(cs) != 1 {
		t.Fatal(cs)
	}
	c := cs[0]
	proof.Check(t, c.ActionType, c.ForwardSQL, c.RollbackSQL)
	proof.RoundTrip(t, db, c.ForwardSQL, c.RollbackSQL, `SELECT coalesce(reloptions @>
 ARRAY['autovacuum_vacuum_scale_factor=0.047','autovacuum_analyze_scale_factor=0.023'],false)
 FROM pg_class WHERE oid='public.orders'::regclass`)
}
