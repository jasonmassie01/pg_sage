package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAnswersStayOnOneDatabaseAndChange(t *testing.T) {
	pool, ctx := recStorePool(t)
	const sql = "ANALYZE public.card_answer"
	q := queueForCard(t, ctx, pool, sql)
	target := AnswerTarget{Database: fmt.Sprintf("shop_%d", q), Kind: "upkeep", Object: "public.card_answer",
		Table: true, SQL: sql, Urgency: "plan"}
	save := func(choice string) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := RecordAnswer(ctx, tx, q, 7, target, choice, "later")
			return err
		})
	}
	if err := save("unknown"); !errors.Is(err, ErrAnswer) {
		t.Fatal(err)
	}
	if err := save("not_now"); err != nil {
		t.Fatal(err)
	}
	expect := func(key AnswerTarget, state string) {
		t.Helper()
		got, err := AnswerState(ctx, pool, key)
		if err != nil || got != state {
			t.Fatalf("state %q want %q, %v", got, state, err)
		}
	}
	expect(target, "not_now")
	other := target
	other.Database = "archive"
	expect(other, "")
	other = target
	other.SQL = "VACUUM public.card_answer"
	expect(other, "")
	other = target
	other.Urgency = "now"
	expect(other, "more_urgent")
	answers, err := ListAnswers(ctx, pool, target.Database)
	if err != nil || len(answers) != 1 || answers[0].Until == nil ||
		time.Until(*answers[0].Until) < 167*time.Hour {
		t.Fatalf("answers %+v %v", answers, err)
	}
	id := answers[0].ID
	if err := WithdrawAnswer(ctx, pool, "archive", id, 8); !errors.Is(err, ErrAnswer) {
		t.Fatal(err)
	}
	if err := WithdrawAnswer(ctx, pool, target.Database, id, 8); err != nil {
		t.Fatal(err)
	}
	expect(target, "you_decided")
	if err := save("never"); err != nil {
		t.Fatal(err)
	}
	other = target
	other.SQL = "VACUUM public.card_answer"
	expect(other, "never_here")
	other.Object = "public.other"
	expect(other, "")
}

func TestAnswerUrgencyAndTargetBoundaries(t *testing.T) {
	pool, ctx := recStorePool(t)
	const sql = "VACUUM public.critical"
	q := queueForCard(t, ctx, pool, sql)
	key := AnswerTarget{Database: fmt.Sprintf("shop_%d", q), Kind: "upkeep", Object: "public.critical",
		Table: true, SQL: sql, Urgency: "now"}
	save := func(choice string) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := RecordAnswer(ctx, tx, q, 7, key, choice, "")
			return err
		})
	}
	if err := save("never"); !errors.Is(err, ErrAnswer) {
		t.Fatal(err)
	}
	if err := save("not_now"); err != nil {
		t.Fatal(err)
	}
	answers, err := ListAnswers(ctx, pool, key.Database)
	if err != nil || len(answers) != 1 || answers[0].Until == nil ||
		time.Until(*answers[0].Until) > time.Hour {
		t.Fatalf("critical %+v %v", answers, err)
	}
	key.Table = false
	key.Urgency = "plan"
	if err := save("never"); !errors.Is(err, ErrAnswer) {
		t.Fatal(err)
	}
	key = AnswerTarget{}
	if err := save("not_now"); !errors.Is(err, ErrAnswer) {
		t.Fatal(err)
	}
}

// Two copies of a decision may race. The losing proposal must roll back.
func TestAtomicQueueDecision(t *testing.T) {
	pool, ctx := recStorePool(t)
	existing := queueForCard(t, ctx, pool, "ANALYZE public.first")
	var fid int
	if err := pool.QueryRow(ctx, `SELECT finding_id FROM sage.action_queue WHERE id=$1`,
		existing).Scan(&fid); err != nil {
		t.Fatal(err)
	}
	var decision int64
	err := pool.QueryRow(ctx, `INSERT INTO sage.decision (feature,intent,
		target_objects,verdict,risk_tier,reason,evidence,evidence_id)
		VALUES ('optimizer','x','[]','queue_approval','moderate','approval_required',
		'{}','ev-atomic-'||clock_timestamp()::text) RETURNING id`).Scan(&decision)
	if err != nil {
		t.Fatal(err)
	}
	s := NewActionStore(pool)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.Propose(WithQueueDecision(ctx, decision), nil, fid,
				"ANALYZE public.second", "", "safe")
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) {
		t.Fatalf("competing proposals: %v, %v", a, b)
	}
	var all, linked int
	err = pool.QueryRow(ctx, `SELECT count(*),count(d.id) FROM sage.action_queue q
		LEFT JOIN sage.decision d ON d.queue_id=q.id AND d.resolved_at IS NOT NULL
		WHERE q.finding_id=$1 AND q.id<>$2`, fid, existing).Scan(&all, &linked)
	if err != nil || all != 1 || linked != 1 {
		t.Fatalf("all=%d linked=%d err=%v", all, linked, err)
	}
}
