package rca

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/reach"
)

// Outage history becomes writable only after contact returns. Use the
// ordinary incident schema without re-paging or initiating model work.
func NewOutageRecord(db string, s reach.Status) *Incident {
	if !s.Closed || s.Recovered.IsZero() || s.Since.IsZero() || s.Recovered.Before(s.Since) {
		return nil
	}
	text := s.Cause.Sentence(db)
	return &Incident{
		ID: newUUID(), DatabaseName: db, DetectedAt: s.Since, LastDetectedAt: s.Recovered,
		Severity: "critical", RootCause: text, Source: "deterministic", Confidence: 1,
		SignalIDs: []string{s.Cause.Signal()}, OccurrenceCount: 1,
		CausalChain: []ChainLink{{Order: 1, Signal: s.Cause.Signal(), Description: text,
			Evidence: "Two connection attempts failed on consecutive checks."}},
		ResolvedAt: &s.Recovered, ResolvedBy: ResolvedByAuto,
		ResolutionReason: "The database answered for a full minute.",
	}
}

func ArchiveOutage(ctx context.Context, pool *pgxpool.Pool, record *Incident) error {
	_, _, err := insertIncident(ctx, pool, record)
	return err
}
