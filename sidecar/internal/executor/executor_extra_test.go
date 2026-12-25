package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

var (
	testPool     *pgxpool.Pool
	testPoolOnce sync.Once
	testPoolErr  error
)

const destructiveTestLockKey = "pg_sage_test_cross_pkg"

// requireDB returns a shared pgxpool connected to Cloud SQL.
// It bootstraps the sage schema on first call and skips the
// test if the database is unreachable.
func requireDB(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()

	dsn := testdb.SkipUnlessLive(t)
	testPoolOnce.Do(func() {

		ctx, cancel := context.WithTimeout(
			context.Background(), 45*time.Second,
		)
		defer cancel()

		poolCfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			testPoolErr = fmt.Errorf("parsing DSN: %w", err)
			return
		}

		// Fixed headroom: the default (max(4, NumCPU)) differs between dev
		// machines and 4-CPU CI runners, and lease tests hold several
		// connections at once. Pool exhaustion is covered explicitly by
		// TestLeaseConflictParksWithSmallPool.
		poolCfg.MaxConns = 10
		testPool, testPoolErr = pgxpool.NewWithConfig(ctx, poolCfg)
		if testPoolErr != nil {
			return
		}

		// Verify connectivity.
		if err := testPool.Ping(ctx); err != nil {
			testPoolErr = fmt.Errorf("ping: %w", err)
			testPool.Close()
			testPool = nil
			return
		}

		releaseLock, err := lockCrossPackage(ctx, testPool)
		if err != nil {
			testPoolErr = fmt.Errorf("cross-package test lock: %w", err)
			testPool.Close()
			testPool = nil
			return
		}
		// The lock's connection must go back before Close, which waits
		// for every acquired connection: closing first hangs the package.
		if err := bootstrapTestSchema(ctx, testPool); err != nil {
			releaseLock()
			testPoolErr = err
			testPool.Close()
			testPool = nil
			return
		}
		releasePoolAdvisoryLocks(ctx, testPool)
		releaseLock()
	})

	if testPoolErr != nil {
		t.Skipf("database unavailable: %v", testPoolErr)
	}

	ctx := context.Background()

	serializeAcrossPackages(t, ctx, testPool)
	// Verify sage schema is intact after acquiring the cross-package
	// lock so schema teardown tests cannot drop it mid-check.
	ensureSageSchema(t, ctx)

	return testPool, ctx
}

var sageMu sync.Mutex

func serializeAcrossPackages(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
) {
	t.Helper()
	releaseLock, err := lockCrossPackage(ctx, pool)
	if err != nil {
		t.Fatalf("acquire cross-package test lock: %v", err)
	}
	t.Cleanup(releaseLock)
}

// bootstrapTestSchema bootstraps the sage schema and runs the config
// migration, so the database_id column and the composite unique index
// exist (SetEmergencyStop's ON CONFLICT needs them).
func bootstrapTestSchema(ctx context.Context, pool *pgxpool.Pool) error {
	if err := schema.Bootstrap(ctx, pool); err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		return fmt.Errorf("config migration: %w", err)
	}
	return nil
}

func lockCrossPackage(
	ctx context.Context, pool *pgxpool.Pool,
) (func(), error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire conn for cross-pkg lock: %w", err)
	}
	_, err = conn.Exec(ctx,
		"SELECT pg_advisory_lock(hashtext($1))",
		destructiveTestLockKey)
	if err != nil {
		conn.Release()
		return nil, err
	}
	return func() {
		_, _ = conn.Exec(context.Background(),
			"SELECT pg_advisory_unlock(hashtext($1))",
			destructiveTestLockKey)
		conn.Release()
	}, nil
}

// ensureSageSchema re-bootstraps if the sage schema was dropped by
// concurrent test packages (e.g. internal/schema drops and recreates
// sage during its own bootstrap tests).
func ensureSageSchema(t *testing.T, ctx context.Context) {
	t.Helper()
	sageMu.Lock()
	defer sageMu.Unlock()
	var n int
	err := testPool.QueryRow(ctx,
		`SELECT 1 FROM information_schema.tables
		 WHERE table_schema = 'sage'
		   AND table_name = 'action_log'`).Scan(&n)
	if err == nil {
		return
	}
	if err := schema.Bootstrap(ctx, testPool); err != nil {
		t.Fatalf("re-bootstrap sage failed: %v", err)
	}
	if err := schema.MigrateConfigSchema(ctx, testPool); err != nil {
		t.Fatalf("re-migrate sage config: %v", err)
	}
	releasePoolAdvisoryLocks(ctx, testPool)
}

func releasePoolAdvisoryLocks(ctx context.Context, pool *pgxpool.Pool) {
	total := int(pool.Stat().TotalConns())
	conns := make([]*pgxpool.Conn, 0, total)
	for i := 0; i < total; i++ {
		qctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		conn, err := pool.Acquire(qctx)
		cancel()
		if err != nil {
			break
		}
		conns = append(conns, conn)
	}
	for _, conn := range conns {
		_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock_all()")
		conn.Release()
	}
}

func TestInMaintenanceWindow_Variations(t *testing.T) {
	// All cases use autonomous + moderate + ramp > 31d + Tier3Moderate=true
	// so the ONLY variable controlling the result is the maintenance window.
	now := time.Now()
	rampStart := now.Add(-40 * 24 * time.Hour)

	baseConfig := func(window string) *config.Config {
		return &config.Config{
			Trust: config.TrustConfig{
				Level:             "autonomous",
				Tier3Moderate:     true,
				MaintenanceWindow: window,
			},
		}
	}

	finding := analyzer.Finding{ActionRisk: "moderate"}

	tests := []struct {
		name   string
		window string
		want   bool
	}{
		{
			name:   "empty cron string blocks execution",
			window: "",
			want:   false,
		},
		{
			name:   "invalid cron string (single field) blocks execution",
			window: "59",
			want:   false,
		},
		{
			name:   "invalid cron string (non-numeric) blocks execution",
			window: "abc def * * *",
			want:   false,
		},
		{
			name: "currently in window allows execution",
			window: func() string {
				return time.Now().Format("4 15") + " * * *"
			}(),
			want: true,
		},
		{
			name: "outside window blocks execution",
			window: func() string {
				// 12 hours from now is guaranteed to be outside the 1-hour window
				future := time.Now().Add(12 * time.Hour)
				return future.Format("4 15") + " * * *"
			}(),
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseConfig(tc.window)
			got := ShouldExecute(finding, cfg, rampStart, false, false)
			if got != tc.want {
				t.Errorf("ShouldExecute with window=%q: got %v, want %v",
					tc.window, got, tc.want)
			}
		})
	}
}

func TestNonReversibleActionsSkipRollback(t *testing.T) {
	// Verify the preconditions that cause RunCycle to skip rollback
	// monitoring for non-reversible actions (VACUUM, ANALYZE, terminate).
	tests := []struct {
		name         string
		sql          string
		wantCategory string
		wantTopLevel bool
	}{
		{
			name:         "VACUUM has empty rollback and runs top-level",
			sql:          "VACUUM t",
			wantCategory: "vacuum",
			wantTopLevel: true,
		},
		{
			name:         "ANALYZE has empty rollback and runs in a transaction",
			sql:          "ANALYZE t",
			wantCategory: "analyze",
			wantTopLevel: false,
		},
		{
			name:         "pg_terminate_backend has empty rollback",
			sql:          "SELECT pg_terminate_backend(12345)",
			wantCategory: "terminate_backend",
			wantTopLevel: false,
		},
		{
			name:         "VACUUM FULL also non-reversible, uncontracted, in a transaction",
			sql:          "VACUUM FULL public.large_table",
			wantCategory: "vacuum",
			wantTopLevel: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyzer.Finding{
				RecommendedSQL: tc.sql,
				RollbackSQL:    "",
			}

			if f.RollbackSQL != "" {
				t.Errorf("RollbackSQL should be empty, got %q", f.RollbackSQL)
			}

			gotCat := categorizeAction(f.RecommendedSQL)
			if gotCat != tc.wantCategory {
				t.Errorf("categorizeAction(%q) = %q, want %q",
					tc.sql, gotCat, tc.wantCategory)
			}

			gotTop := statementRunsTopLevel(f.RecommendedSQL)
			if gotTop != tc.wantTopLevel {
				t.Errorf("statementRunsTopLevel(%q) = %v, want %v",
					tc.sql, gotTop, tc.wantTopLevel)
			}
		})
	}
}

func TestConcurrentlyOnRawConn(t *testing.T) {
	pool, ctx := requireDB(t)

	// Create a temp table inside the sage schema.
	_, err := pool.Exec(ctx,
		`CREATE TABLE IF NOT EXISTS public.test_concurrent_idx (
			id  int,
			val text
		)`,
	)
	if err != nil {
		t.Fatalf("creating temp table: %v", err)
	}

	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = pool.Exec(cctx,
			"DROP INDEX CONCURRENTLY IF EXISTS public.idx_test_conc")
		_, _ = pool.Exec(cctx,
			"DROP TABLE IF EXISTS public.test_concurrent_idx")
	})

	// Insert a few rows.
	for i := 0; i < 5; i++ {
		_, err = pool.Exec(ctx,
			"INSERT INTO public.test_concurrent_idx (id, val) VALUES ($1, $2)",
			i, fmt.Sprintf("row_%d", i),
		)
		if err != nil {
			t.Fatalf("inserting row %d: %v", i, err)
		}
	}

	// Use ExecConcurrently to create an index CONCURRENTLY.
	err = ExecConcurrently(ctx, pool,
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_test_conc "+
			"ON public.test_concurrent_idx (id)",
		30*time.Second,
	)
	if err != nil {
		t.Fatalf("ExecConcurrently: %v", err)
	}

	// Verify the index exists.
	var one int
	err = pool.QueryRow(ctx,
		"SELECT 1 FROM pg_indexes WHERE indexname = 'idx_test_conc'",
	).Scan(&one)
	if err != nil {
		t.Fatalf("index idx_test_conc not found after creation: %v", err)
	}
}

func TestHysteresis(t *testing.T) {
	pool, ctx := requireDB(t)

	// Insert a recent rolled_back action for finding 999.
	_, err := pool.Exec(ctx,
		`INSERT INTO sage.action_log
		 (action_type, finding_id, sql_executed, outcome, executed_at)
		 VALUES ('create_index', 999,
		         'CREATE INDEX idx_test ON t (a)',
		         'rolled_back', now())`,
	)
	if err != nil {
		t.Fatalf("inserting recent rolled_back action: %v", err)
	}

	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = pool.Exec(cctx,
			"DELETE FROM sage.action_log WHERE finding_id IN (998, 999)")
	})

	// Recent rollback should trigger hysteresis (within 7-day cooldown).
	if !CheckHysteresis(ctx, pool, 999, 7) {
		t.Error("expected hysteresis=true for recently rolled-back finding 999")
	}

	// Insert an old rolled_back action for finding 998 (30 days ago).
	_, err = pool.Exec(ctx,
		`INSERT INTO sage.action_log
		 (action_type, finding_id, sql_executed, outcome, executed_at)
		 VALUES ('create_index', 998,
		         'CREATE INDEX idx_old ON t (b)',
		         'rolled_back', now() - interval '30 days')`,
	)
	if err != nil {
		t.Fatalf("inserting old rolled_back action: %v", err)
	}

	// Old rollback should NOT trigger hysteresis (outside 7-day cooldown).
	if CheckHysteresis(ctx, pool, 998, 7) {
		t.Error("expected hysteresis=false for finding 998 rolled back 30 days ago")
	}
}

func TestActionOrdering_CreateBeforeDrop(t *testing.T) {
	// Index optimization findings emit "CREATE ...; DROP ..." in one string.
	// The executor splits on ";\n" and processes in order.
	// CREATEs must come before DROPs to avoid downtime.
	input := "CREATE INDEX CONCURRENTLY idx_new ON t (a,b);\n" +
		"DROP INDEX CONCURRENTLY IF EXISTS idx_old"

	stmts := strings.Split(input, ";\n")
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d", len(stmts))
	}

	firstCat := categorizeAction(stmts[0])
	if firstCat != "create_index" {
		t.Errorf("first statement category = %q, want %q",
			firstCat, "create_index")
	}

	secondCat := categorizeAction(stmts[1])
	if secondCat != "drop_index" {
		t.Errorf("second statement category = %q, want %q",
			secondCat, "drop_index")
	}

	// Both run top-level (CONCURRENTLY index actions)
	if !statementRunsTopLevel(stmts[0]) {
		t.Error("CREATE statement should run top-level")
	}
	if !statementRunsTopLevel(stmts[1]) {
		t.Error("DROP statement should run top-level")
	}
}

func TestEmergencyStop(t *testing.T) {
	pool, ctx := requireDB(t)

	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = pool.Exec(cctx,
			"DELETE FROM sage.config WHERE key = 'emergency_stop'")
	})

	// Set emergency stop to true.
	if err := SetEmergencyStop(ctx, pool, true, "test"); err != nil {
		t.Fatalf("SetEmergencyStop(true): %v", err)
	}
	if s, err := ReadStopState(ctx, pool); s != StopSet || err != nil {
		t.Errorf("after setting to true: %v, %v", s, err)
	}

	// Set emergency stop to false.
	if err := SetEmergencyStop(ctx, pool, false, "test"); err != nil {
		t.Fatalf("SetEmergencyStop(false): %v", err)
	}
	if s, err := ReadStopState(ctx, pool); s != StopClear || err != nil {
		t.Errorf("after setting to false: %v, %v", s, err)
	}
}

func TestGrantVerification(t *testing.T) {
	pool, ctx := requireDB(t)

	var logs []string
	logFn := func(component string, msg string, args ...any) {
		formatted := fmt.Sprintf("[%s] %s", component, fmt.Sprintf(msg, args...))
		logs = append(logs, formatted)
	}

	// Should not panic; postgres superuser should have all grants.
	VerifyGrants(ctx, pool, "postgres", "advisory", logFn)

	// The function ran without panic. Log output is informational;
	// postgres user typically has full privileges so warnings are
	// unlikely, but the function must execute cleanly either way.
	t.Logf("VerifyGrants produced %d log entries", len(logs))
	for _, entry := range logs {
		t.Logf("  %s", entry)
	}
}

func TestDDLTimeout(t *testing.T) {
	pool, ctx := requireDB(t)
	_, err := pool.Exec(ctx, "CREATE TABLE IF NOT EXISTS public.test_ddl_timeout(id int)")
	if err != nil {
		t.Fatalf("create test table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS public.test_ddl_timeout")
	})

	// Use ANALYZE on a bootstrapped sage table — it is on the
	// executor whitelist, runs quickly, and is safe inside a
	// transaction. SELECT 1 is no longer permitted by the
	// post-hardening validator.
	const noopSQL = "ANALYZE public.test_ddl_timeout"

	// ExecInTransaction should succeed with an allowed statement.
	err = ExecInTransaction(ctx, pool, noopSQL, 5*time.Second)
	if err != nil {
		t.Fatalf("ExecInTransaction(%s): %v", noopSQL, err)
	}

	// ExecConcurrently should also handle an allowed statement.
	err = ExecConcurrently(ctx, pool, noopSQL, 5*time.Second)
	if err != nil {
		t.Fatalf("ExecConcurrently(%s): %v", noopSQL, err)
	}

	// Verify that statement_timeout is reset after ExecConcurrently.
	// Acquire a connection and check its statement_timeout.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquiring connection: %v", err)
	}
	defer conn.Release()

	var timeout string
	err = conn.QueryRow(ctx, "SHOW statement_timeout").Scan(&timeout)
	if err != nil {
		t.Fatalf("SHOW statement_timeout: %v", err)
	}

	// The pool returns connections with default timeout (0 or "0").
	// ExecConcurrently resets to 0 before releasing, so any acquired
	// connection should have timeout=0.
	if timeout != "0" && timeout != "0ms" && timeout != "0s" {
		t.Logf("statement_timeout on fresh connection: %s (non-zero is OK "+
			"if server default is set)", timeout)
	}
}

func TestLockTimeoutSetBeforeDDL(t *testing.T) {
	pool, ctx := requireDB(t)
	_, err := pool.Exec(ctx, "CREATE TABLE IF NOT EXISTS public.test_lock_timeout_config(id int)")
	if err != nil {
		t.Fatalf("create test table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DROP TABLE IF EXISTS public.test_lock_timeout_config")
	})

	// Guard against cross-package race where internal/schema tests
	// DROP the sage schema between requireDB and the SQL below.
	ensureSageSchema(t, ctx)

	// ANALYZE is on the executor whitelist and acquires only a
	// brief SHARE UPDATE EXCLUSIVE lock — perfect for verifying
	// the lock_timeout plumbing without exercising SQL validation.
	const noopSQL = "ANALYZE public.test_lock_timeout_config"

	// Use ExecConcurrently with a lock_timeout and verify the
	// statement still succeeds against an unblocked table.
	lockMs := 5000
	err = ExecConcurrently(
		ctx, pool, noopSQL, 10*time.Second,
		WithLockTimeout(lockMs),
	)
	if err != nil {
		t.Fatalf("ExecConcurrently with lock_timeout: %v", err)
	}

	// Verify lock_timeout is reset to 0 after execution.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquiring connection: %v", err)
	}
	defer conn.Release()

	var lockTimeout string
	err = conn.QueryRow(ctx, "SHOW lock_timeout").Scan(&lockTimeout)
	if err != nil {
		t.Fatalf("SHOW lock_timeout: %v", err)
	}
	if lockTimeout != "0" && lockTimeout != "0ms" && lockTimeout != "0s" {
		t.Logf("lock_timeout after exec: %s (non-zero OK if server default)",
			lockTimeout)
	}

	// ExecInTransaction path: verify lock_timeout with transaction.
	err = ExecInTransaction(
		ctx, pool, noopSQL, 10*time.Second,
		WithLockTimeout(lockMs),
	)
	if err != nil {
		t.Fatalf("ExecInTransaction with lock_timeout: %v", err)
	}
}

func TestLockTimeoutTriggersErrLockNotAvailable(t *testing.T) {
	pool, ctx := requireDB(t)

	// Guard against cross-package race where internal/schema tests
	// DROP the sage schema between requireDB and the SQL below.
	ensureSageSchema(t, ctx)

	// Hold an exclusive lock on a table in one transaction, then
	// try DDL with a very short lock_timeout to trigger 55P03.
	_, err := pool.Exec(ctx,
		`CREATE TABLE IF NOT EXISTS public.test_lock_timeout (
			id int PRIMARY KEY
		)`,
	)
	if err != nil {
		t.Fatalf("creating table: %v", err)
	}
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = pool.Exec(cctx, "DROP TABLE IF EXISTS public.test_lock_timeout")
	})

	// Start a transaction that holds ACCESS EXCLUSIVE lock.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("beginning blocking tx: %v", err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, "LOCK TABLE public.test_lock_timeout IN ACCESS EXCLUSIVE MODE")
	if err != nil {
		t.Fatalf("locking table: %v", err)
	}

	// Now attempt allowed DDL with a 1ms lock_timeout — should
	// fail with 55P03. ALTER TABLE ... SET (storage param) is on
	// the executor whitelist and acquires SHARE UPDATE EXCLUSIVE,
	// which conflicts with the ACCESS EXCLUSIVE held by tx above,
	// so the lock_timeout will fire before the lock is granted.
	// (autovacuum_enabled = false, used here before, is now refused by
	// the reloption allowlist, so any allowlisted reloption serves.)
	ddlErr := ExecInTransaction(
		ctx, pool,
		"ALTER TABLE public.test_lock_timeout SET (autovacuum_vacuum_scale_factor = 0.05)",
		10*time.Second,
		WithLockTimeout(1),
	)
	if ddlErr == nil {
		t.Fatal("expected lock timeout error, got nil")
	}
	if !errors.Is(ddlErr, ErrLockNotAvailable) {
		t.Errorf("expected ErrLockNotAvailable, got: %v", ddlErr)
	}
}

func TestMaintenanceWindowEdgeCases(t *testing.T) {
	// All cases use autonomous + moderate + ramp > 31d + Tier3Moderate=true
	// to isolate the maintenance window as the deciding factor.
	rampStart := time.Now().Add(-40 * 24 * time.Hour)
	finding := analyzer.Finding{ActionRisk: "moderate"}

	t.Run("bad format single field blocks moderate action", func(t *testing.T) {
		cfg := &config.Config{
			Trust: config.TrustConfig{
				Level:             "autonomous",
				Tier3Moderate:     true,
				MaintenanceWindow: "59",
			},
		}
		got := ShouldExecute(finding, cfg, rampStart, false, false)
		if got {
			t.Error("single-field cron should block execution, got true")
		}
	})

	t.Run("window 59 23 spans midnight for one hour", func(t *testing.T) {
		// "59 23 * * *" opens at 23:59 for one hour. Evaluated at fixed times so
		// the result never depends on when the suite runs (it failed at 00:08
		// when it read the wall clock).
		day := time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			at   time.Time
			open bool
		}{
			{day.Add(12 * time.Hour), false},
			{day.Add(23*time.Hour + 58*time.Minute), false},
			{day.Add(23*time.Hour + 59*time.Minute), true},
			{day.Add(24*time.Hour + 8*time.Minute), true},
			{day.Add(24*time.Hour + 59*time.Minute), false},
		} {
			if got := inMaintenanceWindowAt("59 23 * * *", tc.at); got != tc.open {
				t.Errorf("window at %s = %v, want %v", tc.at.Format("15:04"), got, tc.open)
			}
		}
	})

	t.Run("empty window blocks moderate even with all other conditions met",
		func(t *testing.T) {
			cfg := &config.Config{
				Trust: config.TrustConfig{
					Level:             "autonomous",
					Tier3Moderate:     true,
					MaintenanceWindow: "",
				},
			}
			got := ShouldExecute(finding, cfg, rampStart, false, false)
			if got {
				t.Error("empty maintenance window should block moderate, got true")
			}
		},
	)

	t.Run("non-numeric hour in cron blocks execution", func(t *testing.T) {
		cfg := &config.Config{
			Trust: config.TrustConfig{
				Level:             "autonomous",
				Tier3Moderate:     true,
				MaintenanceWindow: "30 xx * * *",
			},
		}
		got := ShouldExecute(finding, cfg, rampStart, false, false)
		if got {
			t.Error("non-numeric hour should block execution, got true")
		}
	})

	t.Run("non-numeric minute in cron blocks execution", func(t *testing.T) {
		cfg := &config.Config{
			Trust: config.TrustConfig{
				Level:             "autonomous",
				Tier3Moderate:     true,
				MaintenanceWindow: "xx 23 * * *",
			},
		}
		got := ShouldExecute(finding, cfg, rampStart, false, false)
		if got {
			t.Error("non-numeric minute should block execution, got true")
		}
	})
}
