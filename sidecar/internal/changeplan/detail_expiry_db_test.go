package changeplan

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A review plan's detail says when its evidence, and with it approval,
// expires: the binding's expires_at, only while the binding names the
// plan's current hash.
func TestDetailCarriesReviewEvidenceExpiry(t *testing.T) {
	pool := planPool(t, "detail_expiry")
	ctx := context.Background()
	s := NewStore(pool)
	p := mustCreate(t, s, chain(1, 101))
	other := mustCreate(t, s, chain(1, 102))
	// Only the review path may write this attribution (Create refuses it).
	_, err := pool.Exec(ctx, `UPDATE sage.plan SET origin_ref=$1 WHERE id=$2`,
		reviewPrefix+"1", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	var run int64
	err = pool.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version)
  VALUES ('orders','review','v1') RETURNING id`).Scan(&run)
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Date(2026, 12, 18, 11, 30, 0, 0, time.UTC)
	hex := strings.Repeat("ab", 32)
	_, err = pool.Exec(ctx, `INSERT INTO sage.review_proposal(run_id,plan_id,database_name,
  physical_database,database_oid,revision,binding_hash,plan_hash,finding_id,expires_at)
  SELECT $1,$2,'orders',current_database(),d.oid,$3,$3,$4,11,$5
  FROM pg_database d WHERE d.datname=current_database()`, run, p.ID, hex, p.PlanHash, expires)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Detail(ctx, p.ID)
	if err != nil || d.EvidenceExpiresAt == nil || !d.EvidenceExpiresAt.Equal(expires) {
		t.Fatalf("review plan expiry %v (want %v): %v", d.EvidenceExpiresAt, expires, err)
	}
	d, err = s.Detail(ctx, other.ID)
	if err != nil || d.EvidenceExpiresAt != nil {
		t.Fatalf("operator plan expiry %v: %v", d.EvidenceExpiresAt, err)
	}
	// A binding made on another physical database (a restore or a clone)
	// cannot authorize the plan here, so it has no expiry to show.
	for _, moved := range []string{
		`UPDATE sage.review_proposal SET physical_database='elsewhere' WHERE plan_id=$1`,
		`UPDATE sage.review_proposal SET physical_database=current_database(),
   database_oid=(database_oid::bigint+1)::oid WHERE plan_id=$1`,
	} {
		if _, err = pool.Exec(ctx, moved, p.ID); err != nil {
			t.Fatal(err)
		}
		d, err = s.Detail(ctx, p.ID)
		if err != nil || d.EvidenceExpiresAt != nil {
			t.Fatalf("expiry of a binding for another database %v: %v", d.EvidenceExpiresAt, err)
		}
	}
	if _, err = pool.Exec(ctx, `UPDATE sage.review_proposal SET plan_hash=$1 WHERE plan_id=$2`,
		hex, p.ID); err != nil {
		t.Fatal(err)
	}
	d, err = s.Detail(ctx, p.ID)
	if err != nil || d.EvidenceExpiresAt != nil {
		t.Fatalf("expiry of a binding for another hash %v: %v", d.EvidenceExpiresAt, err)
	}
}
