//go:build integration

package analyzer

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

type DetectorFindings struct {
	Duplicates []Finding
	MissingFK  []Finding
	Sequences  []Finding
	Safety     []Finding
	Statistics []Finding
}

// RecurringDetectorFixture runs the production rules against one unchanged catalog.
func RecurringDetectorFixture(t *testing.T, db *pgxpool.Pool) DetectorFindings {
	t.Helper()
	cfg := config.DefaultConfig()
	s, err := collector.ReadDetectorFixture(t.Context(), db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return DetectorFindings{
		Duplicates: ruleDuplicateIndexes(s, nil, cfg, nil),
		MissingFK:  ruleMissingFKIndexes(s, nil, cfg, nil),
		Sequences:  ruleSequenceExhaustion(s, nil, cfg, nil),
		Safety:     ruleSafety(s, nil, cfg, nil),
		Statistics: ruleStaleStatistics(s, nil, cfg, nil),
	}
}
