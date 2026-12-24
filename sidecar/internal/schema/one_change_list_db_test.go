//go:build integration

package schema

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestChangeSourcesRemainUniqueAndNeverMixProviderCommandsWithSQL(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "change_sources"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sage.managed_change_proposals
 (fingerprint,provider,mechanism,target,parameter,value,reboot_required,proposal,status)
 SELECT 'v2:'||n,'rds','group','shop','work_mem',n::text,false,'{}',s
 FROM unnest(ARRAY['pending','pending','approved','rejected']) WITH ORDINALITY x(s,n)`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = Bootstrap(ctx, pool); err != nil {
			t.Fatal(err)
		}
		var open, pending, executable int
		err = pool.QueryRow(ctx, `SELECT count(DISTINCT origin_ref),
   count(*) FILTER(WHERE status='pending'),count(queue_id)
   FROM sage.open_changes WHERE action_type='managed_parameter'`).
			Scan(&open, &pending, &executable)
		if err != nil || open != 3 || pending != 2 || executable != 0 {
			t.Fatalf("%d open, %d pending, %d queued: %v", open, pending, executable, err)
		}
	}
	_, err = pool.Exec(ctx, `UPDATE sage.managed_change_proposals SET status='applied'
 WHERE status='approved'`)
	if err != nil {
		t.Fatal(err)
	}
	var open int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sage.open_changes").Scan(&open)
	if err != nil || open != 2 {
		t.Fatalf("provider state: %d %v", open, err)
	}
}

func TestCarrierClosesOnlyAfterLastDecision(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "change_proof"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `WITH f AS (INSERT INTO sage.findings
 (category,severity,title,object_identifier,detail)
 SELECT c,'info','shop',c,'{}' FROM unnest(ARRAY['agent_ask','invalid_index']) AS c
 RETURNING id,category)
 INSERT INTO sage.action_queue(finding_id,proposed_sql,action_risk,action_type)
 SELECT id,'ANALYZE public.shop','safe','analyze_table' FROM f`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE sage.action_queue SET payload=jsonb_build_object(
 'oversized',repeat('a',65536))`); err == nil {
		t.Fatal("unbounded payload accepted")
	}
	for _, v := range []struct {
		status string
		open   int
	}{{"pending", 2}, {"approved", 2}, {"executed", 1}} {
		if _, err = pool.Exec(ctx, "UPDATE sage.action_queue SET status=$1", v.status); err != nil {
			t.Fatal(err)
		}
		var open, real int
		err = pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE category='invalid_index')
   FROM sage.findings WHERE status='open' AND object_identifier IN ('invalid_index','agent_ask')`).
			Scan(&open, &real)
		if err != nil || open != v.open || real != 1 {
			t.Fatalf("%s: %d %d %v", v.status, open, real, err)
		}
	}
}
