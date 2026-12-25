package workpack

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// Keep origin outside the sealed sections. Replaying a stored observation
// or deriving a model tier cannot establish continuity with a live pool.
type relationOrigin struct {
	monitored, store *pgxpool.Pool
	partition        int
	nullOnly         bool
	epoch            time.Time
}

func relationSource(db any, st histstore.Store, epoch time.Time) relationOrigin {
	monitored, _ := db.(*pgxpool.Pool)
	store, _ := st.DB().(*pgxpool.Pool)
	pred, _ := st.Bind("{db:s}")
	return relationOrigin{monitored: monitored, store: store, partition: st.DatabaseID(),
		nullOnly: !st.Scoped() && pred != "true", epoch: epoch}
}

// RelationEpochFor returns the measured relation statistics epoch only for
// the original fresh pack and unchanged history placement. Zero means unknown.
func (p *Pack) RelationEpochFor(db *pgxpool.Pool) time.Time {
	if p == nil || db == nil || db != p.origin.monitored || p.origin.store == nil {
		return time.Time{}
	}
	if relationSource(db, histstore.Resolve(db), p.origin.epoch) != p.origin {
		return time.Time{}
	}
	return p.origin.epoch
}
