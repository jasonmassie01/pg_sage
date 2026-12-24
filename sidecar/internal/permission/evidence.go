package permission

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EvidenceTarget uses the permission identity so cloned metadata cannot transfer
// a person's assertion about the original database to its copy.
func (s *Store) EvidenceTarget(ctx context.Context) (*pgxpool.Pool, string, error) {
	id, err := s.identity(ctx)
	if err != nil {
		return nil, "", err
	}
	return s.db, id, nil
}
