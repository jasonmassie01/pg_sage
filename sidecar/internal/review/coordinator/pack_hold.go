package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/histstore"
)

// The local cleaner reads the investigation directly. The metadata
// cleaner runs separately and has no cross-database join. Pin the exact
// saved row in that store before recording any local evidence reference.
// A failure after the remote write leaves only a bounded hold.
func (e *episode) savePack(ctx context.Context, p *workpack.Pack, built time.Time) error {
	st := histstore.Resolve(e.Pool)
	if !st.Scoped() {
		_, err := workpack.Save(ctx, st, p, built, "sage-review/v1")
		return err
	}
	var until time.Time
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT least(deadline,started_at+interval '90 days')
 FROM sage.review_investigation WHERE `+owns+` AND history_id=$5`,
		e.RunID, e.Owner, e.Revision, e.Database, st.DatabaseID()).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFence
	}
	if err != nil {
		return fmt.Errorf("read review evidence deadline: %w", err)
	}
	saved, err := workpack.Save(ctx, st, p, built, "sage-review/v1")
	if err != nil {
		return err
	}
	tag, err := st.Exec(ctx, `/* pg_sage */ INSERT INTO sage.review_pack_hold AS h
 (pack_id,expires_at)
 SELECT p.id,$3 FROM sage.workload_packs p
 WHERE {db:p} AND p.id=$1 AND p.content_sha256=$2
 ON CONFLICT(pack_id) DO UPDATE SET expires_at=greatest(h.expires_at,excluded.expires_at)`,
		saved.ID, saved.ContentSHA256, until)
	if err != nil {
		return fmt.Errorf("protect remote review evidence: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("remote review evidence no longer exists in its history partition")
	}
	return nil
}
