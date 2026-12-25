//go:build integration

package plan

import (
	"github.com/pg-sage/sidecar/internal/review/report"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
	"testing"
)

// Cases share no mutable inputs. Concurrent consumers exercise the same immutable renderers.

func TestProducerModelTemplatesNeedTheirOwnDecision(t *testing.T) {
	db := proof.Fixture(t, `CREATE TABLE public.orders(region text,country text)`)
	var name string
	if err := db.QueryRow(t.Context(), "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		h    report.Hypothesis
		read string
	}{
		{statsHyp(), `SELECT EXISTS(SELECT FROM pg_statistic_ext
   WHERE stxrelid='public.orders'::regclass)`},
		{hyp("create_index_concurrently", "public.orders(region)"),
			`SELECT EXISTS(SELECT FROM pg_index WHERE indisvalid AND indrelid='public.orders'::regclass)`},
		{hyp("alter_database_guc", "work_mem=64MB", "setting/work_mem"),
			`SELECT EXISTS(SELECT FROM pg_db_role_setting s JOIN pg_database d ON d.oid=s.setdatabase
   WHERE d.datname=current_database() AND s.setrole=0 AND 'work_mem=64MB'=ANY(s.setconfig))`},
	} {
		in := baseInput(t, name)
		in.Report.Hypotheses = []report.Hypothesis{tc.h}
		res, err := Build(t.Context(), in)
		if err != nil || res.Plan == nil || len(res.Plan.Steps) != 2 || len(res.Steps) != 2 ||
			!res.Steps[1].ApprovalRequired {
			t.Fatalf("%s: %+v %v", tc.h.Kind, res, err)
		}
		s := res.Plan.Steps[1]
		proof.Check(t, tc.h.Kind, s.ProposedSQL, s.RollbackSQL)
		proof.RoundTrip(t, db, s.ProposedSQL, s.RollbackSQL, tc.read)
	}
}
