package vectorlab

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type postgresSource struct {
	tx              pgx.Tx
	manifest        Manifest
	extensionSchema string
	vectorType      string
	hnswIndexes     map[string]bool
}

// Run measures one workload in a single bounded read-only repeatable-read snapshot.
func Run(ctx context.Context, pool *pgxpool.Pool, m Manifest) (Report, error) {
	if err := m.Validate(); err != nil {
		return Report{}, err
	}
	if pool == nil {
		return Report{}, errors.New("vector lab requires a database pool")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.TotalTimeoutMS)*time.Millisecond)
	defer cancel()
	started := time.Now().UTC()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Report{}, safeError("begin read-only experiment", err)
	}
	defer rollback(tx)
	s := &postgresSource{tx: tx, manifest: m}
	metadata, err := s.prepare(ctx)
	if err != nil {
		return Report{}, err
	}
	report, err := runExperiment(ctx, s, m)
	if err != nil {
		return Report{}, err
	}
	report.StartedAt, report.PostgresVersion = started, metadata.PostgresVersion
	report.VectorVersion, report.Snapshot = metadata.VectorVersion, metadata.Snapshot
	report.VectorType = s.vectorType
	return report, nil
}

func rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Rollback failure makes pgx destroy the connection; no state returns to the pool.
	_ = tx.Rollback(ctx)
}

// sessionControls are the transaction-local settings for one experiment.
// Statements and lock waits get the per-statement timeout; idle time
// between statements is client latency, so it is bounded by the whole-run
// budget instead (a 25 ms idle limit killed sessions on a GC pause).
func sessionControls(m Manifest) [][2]string {
	timeout := strconv.Itoa(m.StatementTimeoutMS) + "ms"
	return [][2]string{
		{"statement_timeout", timeout}, {"lock_timeout", timeout},
		{"idle_in_transaction_session_timeout", strconv.Itoa(m.TotalTimeoutMS) + "ms"},
		{"plan_cache_mode", "force_custom_plan"}, {"search_path", "pg_catalog"},
		{"work_mem", "16MB"},
	}
}

func (s *postgresSource) prepare(ctx context.Context) (Report, error) {
	for _, setting := range sessionControls(s.manifest) {
		if err := s.setLocal(ctx, setting[0], setting[1]); err != nil {
			return Report{}, err
		}
	}
	var metadata Report
	err := s.tx.QueryRow(ctx, `SELECT e.extversion, n.nspname,
		current_setting('server_version'), pg_current_snapshot()::text
		FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid=e.extnamespace
		WHERE e.extname='vector'`).Scan(&metadata.VectorVersion, &s.extensionSchema,
		&metadata.PostgresVersion, &metadata.Snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return Report{}, errors.New("pgvector extension is required")
	}
	if err != nil {
		return Report{}, safeError("inspect pgvector capabilities", err)
	}
	if err := requireVectorVersion(metadata.VectorVersion, s.manifest); err != nil {
		return Report{}, err
	}
	if s.vectorType, err = s.validateTarget(ctx); err != nil {
		return Report{}, err
	}
	s.hnswIndexes, err = s.loadIndexes(ctx)
	if err == nil && s.manifest.ComparePlanner {
		// Restore the actual session's scan settings before every normal
		// search and every candidate. Keep the shared safety controls.
		if _, err = s.tx.Exec(ctx, "SAVEPOINT pg_sage_planner"); err != nil {
			return Report{}, safeError("save planner settings", err)
		}
	}
	return metadata, err
}

func (s *postgresSource) setLocal(ctx context.Context, name, value string) error {
	_, err := s.tx.Exec(ctx, "SELECT pg_catalog.set_config($1, $2, true)", name, value)
	if err != nil {
		return safeError("set bounded transaction controls", err)
	}
	return nil
}

func (s *postgresSource) observe(
	ctx context.Context, q Query, variant *Variant,
) (observation, error) {
	if err := s.configureScan(ctx, variant); err != nil {
		return observation{}, err
	}
	o, kind, err := s.search(ctx, q, variant == nil)
	if s.manifest.ComparePlanner && kind != "hnsw" {
		// A mixed or unknown plan cannot establish HNSW candidate use.
		o.indexes = nil
	}
	return o, err
}

func (s *postgresSource) ordinary(ctx context.Context, q Query) (observation, string, error) {
	if err := s.restorePlanner(ctx); err != nil {
		return observation{}, "", err
	}
	return s.search(ctx, q, false)
}

func (s *postgresSource) restorePlanner(ctx context.Context) error {
	if _, err := s.tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pg_sage_planner"); err != nil {
		return safeError("restore planner settings", err)
	}
	return nil
}

// Both normal and candidate timings start after inspecting the same bound
// LIMIT k query. Exact truth has its own index-proof order and extra row.
func (s *postgresSource) search(ctx context.Context, q Query,
	exact bool) (observation, string, error) {
	sql, args := buildSQL(s.manifest, s.extensionSchema, s.vectorType, q, exact)
	var indexes []string
	var kind string
	if !exact {
		var err error
		indexes, kind, err = s.planIndexes(ctx, sql, args)
		if err != nil {
			return observation{}, "", err
		}
	}
	started := time.Now()
	rows, err := s.fetch(ctx, sql, args)
	if err != nil {
		return observation{}, "", err
	}
	return observation{rows: rows, indexes: indexes, elapsed: time.Since(started)}, kind, nil
}

// Read after the first ordinary vector query has loaded the extension but
// before the first SET LOCAL for an exact search or candidate.
func (s *postgresSource) effective(ctx context.Context) (Variant, error) {
	v := Variant{Name: "current"}
	err := s.tx.QueryRow(ctx, `SELECT
	  COALESCE(current_setting('hnsw.ef_search',true)::int,0),
	  COALESCE(current_setting('hnsw.iterative_scan',true),''),
	  current_setting('hnsw.max_scan_tuples',true)::int,
	  current_setting('hnsw.scan_mem_multiplier',true)::float8`).
		Scan(&v.EFSearch, &v.IterativeScan, &v.MaxScanTuples, &v.ScanMemMultiplier)
	if err != nil {
		return Variant{}, safeError("read current search settings", err)
	}
	if v.MaxScanTuples == nil || v.ScanMemMultiplier == nil {
		return Variant{}, nil
	}
	return v, nil
}

// boundary reads the exact rows at or nearer than distance (the k-th exact
// distance), with index scans off like the exact baseline.
func (s *postgresSource) boundary(
	ctx context.Context, q Query, distance float64,
) ([]row, error) {
	if err := s.configureScan(ctx, nil); err != nil {
		return nil, err
	}
	sql, args := buildBoundarySQL(s.manifest, s.extensionSchema, s.vectorType, q, distance)
	return s.fetch(ctx, sql, args)
}

func (s *postgresSource) fetch(ctx context.Context, sql string, args []any) ([]row, error) {
	rows, err := s.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, safeError("execute vector search", err)
	}
	defer rows.Close()
	var result []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.distance); err != nil {
			return nil, safeError("read vector result: ID must be non-null scalar", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, safeError("read vector results", err)
	}
	return result, nil
}

func (s *postgresSource) configureScan(ctx context.Context, v *Variant) error {
	settings := scanSettings(v)
	if s.manifest.ComparePlanner && v != nil {
		if err := s.restorePlanner(ctx); err != nil {
			return err
		}
		// Only the requested HNSW controls should vary. Do not switch on
		// an access path the connected role explicitly disabled.
		settings = variantSettings(v)
	}
	for _, setting := range settings {
		if err := s.setLocal(ctx, setting[0], setting[1]); err != nil {
			return err
		}
	}
	return nil
}

// scanSettings are the SET LOCAL values for one measurement: index scans off
// for the exact baseline (nil), or the variant's HNSW knobs with defaults.
func scanSettings(v *Variant) [][2]string {
	if v == nil {
		return [][2]string{{"enable_indexscan", "off"}, {"enable_indexonlyscan", "off"}}
	}
	flags := [][2]string{{"enable_indexscan", "on"}, {"enable_indexonlyscan", "on"}}
	return append(flags, variantSettings(v)...)
}

func variantSettings(v *Variant) [][2]string {
	return [][2]string{{"hnsw.ef_search", strconv.Itoa(v.EFSearch)},
		{"hnsw.iterative_scan", v.IterativeScan},
		{"hnsw.max_scan_tuples", strconv.Itoa(v.maxScanTuples())},
		{"hnsw.scan_mem_multiplier", strconv.FormatFloat(v.scanMemMultiplier(), 'g', -1, 64)}}
}

func safeError(operation string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("%s: PostgreSQL SQLSTATE %s", operation, pgErr.Code)
	}
	return fmt.Errorf("%s: database operation failed; check connectivity, privileges, and schema",
		operation)
}

// requireVectorVersion refuses pgvector before 0.8.0, which lacks the
// iterative-scan settings every variant sets (relaxed_order among them).
func requireVectorVersion(version string, m Manifest) error {
	if supportsIterative(version) {
		return nil
	}
	for _, v := range m.Variants {
		if v.IterativeScan == "relaxed_order" {
			return fmt.Errorf("relaxed_order requires pgvector >= 0.8.0 (found %q)", version)
		}
	}
	return fmt.Errorf("pgvector >=0.8.0 is required for explicit iterative-scan controls "+
		"(found %q)", version)
}

func supportsIterative(version string) bool {
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
		return false
	}
	return major > 0 || (major == 0 && minor >= 8)
}
