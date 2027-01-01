package upgradecheck

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/pgversion"
)

// monitorInterval is how often the case is re-checked on a member that is
// due for an upgrade.
const monitorInterval = 24 * time.Hour

// MonitorOptions configure a Monitor.
type MonitorOptions struct {
	// Provider is the live cloud_environment; nil is "".
	Provider func() string
	// TargetMajor is the major the daily case plans for; 0 is the newest
	// pg_sage knows.
	TargetMajor int
	// Due reports whether a member's major is due for an upgrade; nil is
	// pgversion.NearEOL (where AP-10 reports end of life).
	Due func(major int, now time.Time) bool
	// Now is the clock; nil is time.Now.
	Now              func() time.Time
	StatementTimeout time.Duration // 0: DefaultStatementTimeout
}

// Monitor runs the readiness case in the analyzer (an
// analyzer.SupplementalDetector): once a day, and only for a member whose
// major is at or near end of life. Between runs it reports nothing and
// evaluates nothing. DetectObserved distinguishes an actual target check
// from the daily decision to defer it, which cannot prove a recovery.
type Monitor struct {
	pool      *pgxpool.Pool
	opts      MonitorOptions
	mu        sync.Mutex
	lastRun   time.Time
	evaluated []string
	// attempted is when the latest run started; it equals lastRun when
	// that run completed (ReviewCoverage).
	attempted time.Time
}

var _ analyzer.EvaluatedCategoryReporter = (*Monitor)(nil)

// NewMonitor returns a monitor of pool's database.
func NewMonitor(pool *pgxpool.Pool, opts MonitorOptions) *Monitor {
	if opts.Provider == nil {
		opts.Provider = func() string { return "" }
	}
	if opts.TargetMajor == 0 {
		opts.TargetMajor = pgversion.NewestKnownMajor()
	}
	if opts.Due == nil {
		opts.Due = pgversion.NearEOL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Monitor{pool: pool, opts: opts}
}

var versionSQL = Tag + `SELECT current_setting('server_version_num')::int`

// Detect runs the case when it is due and returns its findings.
func (m *Monitor) Detect(ctx context.Context) ([]analyzer.Finding, error) {
	findings, _, err := m.DetectEvaluated(ctx)
	return findings, err
}

// DetectEvaluated returns the coverage of this run, even if a second caller
// checks the daily timer before the first consumes its findings.
func (m *Monitor) DetectEvaluated(ctx context.Context) ([]analyzer.Finding, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	findings, _, _, err := m.detectLocked(ctx)
	return findings, append([]string(nil), m.evaluated...), err
}

// DetectObserved pairs findings with all identities of the targeted run,
// including passing checks. A missing category is no observation. A present
// category with no identities means the upgrade no longer applies.
func (m *Monitor) DetectObserved(ctx context.Context) (
	[]analyzer.Finding, map[string][]string, error) {
	findings, observed, _, err := m.DetectUpgrade(ctx)
	return findings, observed, err
}

// DetectUpgrade also reports a live source when the daily check is deferred.
// It says nothing about blockers on that source. A timer skip carries no version.
func (m *Monitor) DetectUpgrade(ctx context.Context) (
	[]analyzer.Finding, map[string][]string, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.detectLocked(ctx)
}

func (m *Monitor) detectLocked(ctx context.Context) (
	[]analyzer.Finding, map[string][]string, int, error) {
	m.evaluated = nil
	if m.pool == nil {
		return nil, nil, 0, ErrNoPool
	}
	now := m.opts.Now()
	if !m.lastRun.IsZero() && now.Sub(m.lastRun) < monitorInterval {
		return nil, nil, 0, nil
	}
	m.attempted = now
	timeout := m.opts.StatementTimeout
	if timeout <= 0 {
		timeout = DefaultStatementTimeout
	}
	var versionNum int
	reader := catalogread.New(m.pool, catalogread.Timeouts{Statement: timeout,
		Lock: time.Second})
	if err := reader.QueryRow(ctx, versionSQL).Scan(&versionNum); err != nil {
		return nil, nil, 0, fmt.Errorf("upgrade readiness: read the server version: %w", err)
	}
	major := versionNum / 10000
	due := m.opts.Due(major, now)
	if !due || major >= m.opts.TargetMajor {
		m.lastRun, m.evaluated = now, []string{Category}
		// A live server at the target has no remaining upgrade identities,
		// even when it is years away from its own end of life.
		if major < m.opts.TargetMajor {
			return nil, nil, major, nil
		}
		return nil, map[string][]string{Category: {}}, 0, nil
	}
	rep, err := Run(ctx, m.pool, Target{Major: m.opts.TargetMajor, Method: PGUpgrade,
		Provider: m.opts.Provider()}, Options{StatementTimeout: timeout,
		Now: func() time.Time { return now }})
	if err != nil {
		return nil, nil, 0, err
	}
	m.lastRun, m.evaluated = now, []string{Category}
	checks := rep.observedChecks()
	observed := make([]string, 0, len(checks))
	for _, c := range checks {
		observed = append(observed, checkIdentityKey(rep, c.ID))
	}
	return Findings(rep), map[string][]string{Category: observed}, 0, nil
}

// LastEvaluatedCategories are the categories the latest Detect evaluated
// (analyzer.EvaluatedCategoryReporter): none between runs or after a
// failure, so open findings resolve only after a completed run.
func (m *Monitor) LastEvaluatedCategories() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.evaluated...)
}
