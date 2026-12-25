package backup

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/cloudtel"
	"github.com/pg-sage/sidecar/internal/permission"
)

func Bind(ctx context.Context, s *permission.Store, name string) (Store, error) {
	db, id, err := s.EvidenceTarget(ctx)
	if err != nil {
		return Store{}, err
	}
	return Store{DB: db, Database: name, Identity: id}, nil
}

type Seen struct {
	LastGood *time.Time `json:"last_good,omitempty"`
	Source   string     `json:"source,omitempty"`
	Off      bool       `json:"off"`
	Failing  bool       `json:"failing"`
}

func (in *Input) Observe(ctx context.Context, pool *pgxpool.Pool, name string) (Seen, error) {
	seen := Seen{}
	if rt := cloudtel.Lookup(name); rt != nil {
		if b := rt.Backup(); b != nil {
			in.Off = b.BackupsEnabled != nil && !*b.BackupsEnabled ||
				b.RetentionDays != nil && *b.RetentionDays == 0
			in.Failing = b.NoRecentSuccess
			if at, _, ok := b.LastGood(); ok {
				in.LastGood = at
				seen.LastGood, seen.Source = &at, "host"
			}
		}
	}
	var archive bool
	err := pool.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
  SELECT 1 FROM sage.findings WHERE status='open' AND
  category IN ('wal_archive_failing','wal_archive_stale','backup_stale'))`).Scan(&archive)
	in.Failing = in.Failing || archive
	seen.Failing, seen.Off = in.Failing, in.Off
	return seen, err
}
