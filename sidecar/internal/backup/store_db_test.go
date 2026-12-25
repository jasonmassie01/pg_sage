package backup

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestBackupAnswerSerializesAndOmitsNoteFromAudit(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "backup"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	db := Store{DB: pool, Database: "orders", Identity: "live"}
	owner, note := "own", "private operator reminder"
	edit := Edit{Who: &owner, Note: &note}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := db.Save(ctx, edit, "admin", time.Now())
			results <- err
		}()
	}
	wg.Wait()
	first, second := <-results, <-results
	if (first == nil) == (second == nil) || !errors.Is(errors.Join(first, second), ErrConflict) {
		t.Fatalf("writers: %v %v", first, second)
	}
	row, err := db.Read(ctx)
	if err != nil || row.Version != 1 || row.Note != note || row.Who != "own" {
		t.Fatalf("read %+v %v", row, err)
	}
	var audit string
	err = pool.QueryRow(ctx, `SELECT new_value FROM sage.config_audit
		WHERE key='backup_answer_changed'`).Scan(&audit)
	if err != nil || !strings.Contains(audit, "own") || strings.Contains(audit, note) {
		t.Fatalf("audit included note or omitted owner: %v", err)
	}
	db.Identity = "copy"
	if copy, err := db.Read(ctx); err != nil || copy.Who != "" || copy.Note != "" || copy.Version != 1 {
		t.Fatalf("copy inherited claims: %+v, %v", copy, err)
	}
}
