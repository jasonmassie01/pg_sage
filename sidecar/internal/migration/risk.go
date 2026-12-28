package migration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// RiskAssessor enriches a DDLClassification with live database metrics
// and computes a composite risk score.
type RiskAssessor struct {
	pool         *pgxpool.Pool
	logFn        func(string, string, ...any)
	rowThreshold int64
	timeouts     catalogread.Timeouts // bounds each live-metric read
	repack       *repackCache         // nil without a pool: never named
	// reader, when set, runs the live-metric reads instead of the pool
	// (Review: the caller's bounded querier).
	reader catalogread.Querier
}

// NewRiskAssessor creates a RiskAssessor backed by the given pool.
func NewRiskAssessor(
	pool *pgxpool.Pool,
	logFn func(string, string, ...any),
) *RiskAssessor {
	ra := &RiskAssessor{
		pool: pool, logFn: logFn, rowThreshold: defaultDDLRowThreshold,
		timeouts: catalogread.Default(),
	}
	if pool != nil {
		ra.repack = newRepackCache(ra.probeRepack)
	}
	return ra
}

// SetCatalogReadTimeouts bounds the live-metric reads (table stats,
// activity, locks, replication lag) with the safety configuration's
// statement and lock timeouts (static.md F11): a slow read is cut off and
// the risk is scored from what is known.
func (ra *RiskAssessor) SetCatalogReadTimeouts(t catalogread.Timeouts) { ra.timeouts = t }

// newQuerierAssessor is a RiskAssessor whose live-metric reads run on q
// (already bounded by the caller); nil q scores intrinsic hazards only.
func newQuerierAssessor(
	q catalogread.Querier, rowThreshold int64, logFn func(string, string, ...any),
) *RiskAssessor {
	ra := &RiskAssessor{logFn: logFn, rowThreshold: rowThreshold, reader: q}
	if q != nil {
		ra.repack = newRepackCache(ra.probeRepack)
	}
	return ra
}

// live reports whether the assessor reads live metrics.
func (ra *RiskAssessor) live() bool { return ra.pool != nil || ra.reader != nil }

// catalog is the bounded reader over the assessor's pool, or its querier.
func (ra *RiskAssessor) catalog() catalogread.Querier {
	if ra.reader != nil {
		return ra.reader
	}
	return catalogread.New(ra.pool, ra.timeouts)
}

// Assess queries live database metrics and computes a risk score for
// the given DDL classification. Without a pool only the intrinsic rule
// hazard is scored. A failed live read is logged and scored as unknown;
// it is also kept on the risk (readErr) for callers that must not score a
// migration they could not measure (Review).
func (ra *RiskAssessor) Assess(
	ctx context.Context, c DDLClassification,
) (*DDLRisk, error) {
	risk := &DDLRisk{
		Statement:       c.Statement,
		RuleID:          c.RuleID,
		LockLevel:       c.LockLevel,
		RequiresRewrite: c.RequiresRewrite,
		TableName:       c.TableName,
		SchemaName:      c.SchemaName,
		SessionPID:      c.SessionPID,
		SafeAlternative: ra.safeAlternative(ctx, c),
		Description:     c.Description,
	}

	if ra.live() && c.unknownPath {
		risk.NameAmbiguous = true
		risk.noteReadErr(errors.New("schema context changed in this batch. " +
			"Qualify each table with its schema to check it"))
	} else if c.stale&staleRows != 0 {
		// A successful pre-script lookup would describe the wrong table or row set.
		risk.Description = joinNote(risk.Description, c.adviceNote)
	} else if ra.live() {
		at := time.Now().UTC()
		if c.TableName != "" && c.SchemaName == "" {
			ra.resolveTableSchema(ctx, risk, c.SessionRole)
		}
		if c.TableName != "" && !risk.NameAmbiguous {
			ra.refineConditionalAdd(ctx, c, risk)
			ra.fetchTableStats(ctx, risk)
			ra.fetchPendingLocks(ctx, risk)
		}
		if c.TableName != "" {
			ra.fetchActiveQueries(ctx, risk)
		}
		ra.fetchReplicationLag(ctx, risk)
		// Only a read that succeeded is a measurement to date.
		if risk.Measured.any() {
			risk.MeasuredAt = at
		}
	}

	if risk.NameAmbiguous {
		risk.SafeAlternative = "Name the target schema and recheck this change."
	}
	risk.RiskScore = computeRiskScore(risk)
	capSmallIdleTable(risk, ra.rowThreshold)
	raiseCertainFailure(risk)
	risk.EstimatedLockMs = estimateLockDuration(risk)
	return risk, nil
}

// IF NOT EXISTS still locks the table. Only downgrade the certain row failure
// when this exact column is present now, on the resolved relation.
func (ra *RiskAssessor) refineConditionalAdd(ctx context.Context, c DDLClassification, r *DDLRisk) {
	if !c.conditional || c.stale&staleColumns != 0 || c.RuleID != ruleAddColumnNotNull ||
		c.ColumnName == "" || r.SchemaName == "" || hasTopLevelComma(c.Statement) {
		return
	}
	var colType string
	row := ra.catalog().QueryRow(ctx, columnTypeSQL, r.SchemaName, r.TableName, c.ColumnName)
	err := row.Scan(&colType)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		r.noteReadErr(err)
		return
	}
	r.RuleID = "ddl_alter_table_lock"
	r.Description = "This column already exists. The conditional addition still needs " +
		"an exclusive lock."
	r.SafeAlternative = "Check the existing definition before deciding whether a change is needed."
}
