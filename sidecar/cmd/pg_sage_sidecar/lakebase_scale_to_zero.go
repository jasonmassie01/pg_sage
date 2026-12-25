package main

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/databricksauth"
)

// Seams over the databricksauth endpoint store; tests replace them.
var (
	lakebaseEndpointInfo    = databricksauth.EndpointInfoForHost
	noteScaleToZeroBlockers = databricksauth.NoteScaleToZeroBlockers
)

// warnLakebaseScaleToZero logs one WARN when a freshly opened pool on a
// Lakebase endpoint with scale-to-zero on runs a cadence shorter than the
// suspend timeout (databricks-04). collector is 0 for a pool the collector
// does not read. It changes nothing: collection goes on as configured.
func warnLakebaseScaleToZero(component string, p *pgxpool.Pool, collector time.Duration) {
	if p == nil {
		return
	}
	if msg := scaleToZeroWarning(p.Config(), collector); msg != "" {
		logWarn(component, "%s", msg)
	}
}

type endpointWarnings struct {
	neon sync.Once
}

var startupCosts endpointWarnings

// scaleToZeroWarning returns the warning for pc, or "" for an ordinary host,
// scale-to-zero off, or blockers already reported for the endpoint.
func scaleToZeroWarning(pc *pgxpool.Config, collector time.Duration) string {
	return startupCosts.message(pc, collector)
}

func (w *endpointWarnings) message(pc *pgxpool.Config, collector time.Duration) string {
	if pc == nil || pc.ConnConfig == nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(pc.ConnConfig.Host), ".")
	if strings.HasSuffix(host, ".neon.tech") {
		var msg string
		w.neon.Do(func() {
			msg = "Regular checks can keep Neon awake while your app is idle. " +
				"Review compute costs before monitoring continuously."
		})
		return msg
	}
	endpoint, info, ok := lakebaseEndpointInfo(pc.ConnConfig.Host)
	if !ok {
		return ""
	}
	blockers := databricksauth.ScaleToZeroBlockers(info, collector, pc.MinConns,
		pc.HealthCheckPeriod)
	added := noteScaleToZeroBlockers(endpoint, blockers)
	if len(added) == 0 {
		return ""
	}
	return fmt.Sprintf("Lakebase endpoint %s suspends after %s of inactivity, but pg_sage "+
		"runs %s; the compute may never scale to zero and bills while it runs. "+
		"See docs/lakebase.md#cost-model", endpoint, info.SuspendTimeout,
		strings.Join(added, ", "))
}

// monitoredCollectorInterval is the collector cadence on a monitored pool.
func monitoredCollectorInterval() time.Duration {
	if cfg != nil && cfg.Collector.IntervalSeconds > 0 {
		return time.Duration(cfg.Collector.IntervalSeconds) * time.Second
	}
	return config.DefaultCollectorInterval
}
