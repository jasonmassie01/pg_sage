//go:build integration

package indexes

import (
	"github.com/pg-sage/sidecar/internal/recommendation"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
	"testing"
)

// Cases share no mutable inputs. Concurrent consumers exercise the same immutable renderers.

func TestProducerRecoverEveryConsolidatedIndex(t *testing.T) {
	db := proof.Fixture(t, `CREATE TABLE public.t(a int,b int,c int);
 CREATE INDEX t_a ON public.t(a); CREATE INDEX t_ab ON public.t(a,b);
 CREATE INDEX t_abc ON public.t(a,b,c)`)
	p := mustPack(t, spec("db1", 90, "ok", chainFacts()...))
	cs, _, err := New(measured()).Generate(t.Context(), p, env("db1"))
	if err != nil || len(cs) != 2 {
		t.Fatal(cs, err)
	}
	for _, c := range cs {
		proof.Check(t, c.ActionType, c.ForwardSQL, c.RollbackSQL)
		undo := recommendation.CanonicalInverse(c.ForwardSQL, c.RollbackSQL)
		for i, stmt := range []string{c.ForwardSQL, undo} {
			if _, err = db.Exec(t.Context(), stmt); err != nil {
				t.Fatal(err)
			}
			var ok bool
			err = db.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_index
 WHERE indexrelid=to_regclass($1) AND indisvalid AND indrelid='public.t'::regclass)`,
				c.Target).Scan(&ok)
			if err != nil || ok != (i == 1) {
				t.Fatalf("%s at %d: %v %v", c.Target, i, ok, err)
			}
		}
	}
}
