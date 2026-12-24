package checkup

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestCheckupDayKeepsNewestSnapshotAndComparesNames(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	db := "checkup_" + now.Format("150405.000000")
	defer func() {
		_, err := pool.Exec(ctx, "DELETE FROM sage.checkup_day WHERE database_name=$1", db)
		if err != nil {
			t.Error(err)
		}
	}()
	in := Input{Now: now.AddDate(0, 0, -7), Issues: []Issue{{ID: "a", Title: "old"}, {ID: "b", Title: "kept"}}}
	if err = Save(ctx, pool, db, in); err != nil {
		t.Fatal(err)
	}
	in.Now = now
	in.Issues = []Issue{{ID: "b", Title: "kept"}, {ID: "c", Title: "new"}}
	if err = Save(ctx, pool, db, in); err != nil {
		t.Fatal(err)
	}
	delta, err := Since(ctx, pool, db, in)
	if err != nil || delta == nil || delta.Days != 7 || len(delta.Fixed) != 1 || delta.Fixed[0] != "a" ||
		len(delta.New) != 1 || delta.New[0] != "c" {
		t.Fatalf("wrong comparison: %+v %v", delta, err)
	}
	if other, err := Since(ctx, pool, db+"2", in); err != nil || other != nil {
		t.Fatalf("cross-registration history %+v %v", other, err)
	}
}
