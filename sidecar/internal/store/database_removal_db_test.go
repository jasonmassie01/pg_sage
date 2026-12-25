//go:build integration

package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDeleteReviewedOneWinner(t *testing.T) {
	pool, ctx := requireDBWithClean(t)
	ds := NewDatabaseStore(pool, testKey)
	id, err := ds.Create(ctx, validInput(), 1)
	if err != nil {
		t.Fatal(err)
	}
	row, err := ds.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan error, 2)
	for range 2 {
		go func() { ch <- ds.DeleteReviewed(ctx, *row) }()
	}
	var winners, moved int
	for range 2 {
		err := <-ch
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrRemovalChanged):
			moved++
		default:
			t.Fatal(err)
		}
	}
	if winners != 1 || moved != 1 {
		t.Fatalf("winners %d / changed %d", winners, moved)
	}
	if _, err := ds.Get(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("removal not durable: %v", err)
	}
}

func TestDeleteReviewedRejectsAnUnconfirmedWrite(t *testing.T) {
	pool, ctx := requireDBWithClean(t)
	ds := NewDatabaseStore(pool, testKey)
	id, err := ds.Create(ctx, validInput(), 1)
	if err != nil {
		t.Fatal(err)
	}
	row, err := ds.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `CREATE FUNCTION sage.test_ignore_removal() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER test_ignore_removal BEFORE DELETE ON sage.databases
 FOR EACH ROW EXECUTE FUNCTION sage.test_ignore_removal()`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, "DROP FUNCTION sage.test_ignore_removal() CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	if err := ds.DeleteReviewed(ctx, *row); !errors.Is(err, ErrRemovalChanged) {
		t.Fatalf("a suppressed removal must not report success: %v", err)
	}
	fresh, err := ds.Get(ctx, id)
	if err != nil || fresh.RemovalKey() != row.RemovalKey() {
		t.Fatalf("registration changed %v", err)
	}
}

func TestDeleteReviewedRejectsMissingEvidence(t *testing.T) {
	pool, ctx := requireDBWithClean(t)
	ds := NewDatabaseStore(pool, testKey)
	id, err := ds.Create(ctx, validInput(), 1)
	if err != nil {
		t.Fatal(err)
	}
	row, err := ds.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	invalid := *row
	invalid.UpdatedAt = invalid.UpdatedAt.AddDate(10000, 0, 0)
	if key := row.RemovalKey(); len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		t.Fatal("invalid key")
	}
	for _, rec := range []DatabaseRecord{{}, invalid} {
		if rec.RemovalKey() != "" || !errors.Is(ds.DeleteReviewed(ctx, rec), ErrRemovalChanged) {
			t.Fatal("accepted a missing or malformed revision")
		}
	}
	if _, err := ds.Get(ctx, id); err != nil {
		t.Fatalf("original missing: %v", err)
	}
}
