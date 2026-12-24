package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const ProbeTimeout = 2 * time.Second
const sqlStateUndefinedFunction = "42883"

// ProbeQuerier is the part of a pool the provider probes use.
type ProbeQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Probe identifies one provider by a function or setting that only
// it has. The list and its order are a compatibility contract. A statement
// whose value is one of also names that provider instead: the last one
// carries the Neon and Supabase fallbacks for custom domains, so detection
// stays at five statements.
type Probe struct {
	Provider string
	SQL      string
	Also     []string
}

// Probes is the ordered probe plan used for execution and diagnostics.
// Every call returns fresh slices, including the per-provider aliases.
func Probes() []Probe {
	return []Probe{
		{Provider: "aurora", SQL: "SELECT aurora_version()"},
		{Provider: "rds", SQL: "SELECT current_setting('rds.extensions', true)"},
		{Provider: "alloydb", SQL: "SELECT current_setting('alloydb.iam_authentication', true)"},
		{Provider: "cloud-sql", SQL: "SELECT current_setting('cloudsql.iam_authentication', true)"},
		{Provider: "azure", SQL: azureAndFallbackProbe, Also: []string{"neon", "supabase"}},
	}

}

// The Azure probe checks the more specific HorizonDB marker before the
// shared azure.extensions setting. Neon and Supabase remain the fallbacks.
const azureAndFallbackProbe = `SELECT CASE
 WHEN ` + HorizonDBSettingsSQL + ` THEN 'horizondb'
 WHEN current_setting('azure.extensions', true) IS NOT NULL THEN 'azure'
 WHEN COALESCE(NULLIF(current_setting('neon.tenant_id', true), ''),
   NULLIF(current_setting('neon.timeline_id', true), '')) IS NOT NULL THEN 'neon'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'supabase_admin')
   THEN 'supabase'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'azure_pg_admin')
   THEN 'azure'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'neon_superuser')
   THEN 'neon'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'databricks_superuser')
   THEN 'lakebase'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'alloydbsuperuser')
   THEN 'alloydb'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'cloudsqlsuperuser')
   THEN 'cloud-sql'
 WHEN EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'rds_superuser')
   THEN 'rds'
 END`

type probeRunner struct {
	query   ProbeQuerier
	timeout time.Duration
}

// ProbeOnce uses the same detector for a database health check and for the
// long-running worker. Only a full negative result identifies self-managed.
func ProbeOnce(ctx context.Context, query ProbeQuerier, timeout time.Duration) (string, error) {
	d := probeRunner{query, timeout}
	if err := ctx.Err(); err != nil {
		return "unknown", err
	}
	for _, probe := range Probes() {
		found, err := d.run(ctx, probe)
		if err != nil {
			return "unknown", fmt.Errorf("provider probe %s: %w", probe.Provider, err)
		}
		if found != "" {
			return found, nil
		}
	}
	return "self-managed", nil
}

// run names the provider the probe found, or "" for none. Only "function
// does not exist" and a NULL value mean "not this provider"; every other
// error (connection, timeout, 57014, permission) is returned.
func (d probeRunner) run(parent context.Context, probe Probe) (string, error) {
	ctx, cancel := context.WithTimeout(parent, d.timeout)
	defer cancel()
	var value *string
	err := d.query.QueryRow(ctx, probe.SQL).Scan(&value)
	if err == nil {
		switch {
		case value == nil:
			return "", nil
		case probe.Provider == Azure && (*value == HorizonDB || *value == "lakebase" ||
			*value == "alloydb" || *value == "cloud-sql" || *value == "rds"):
			return *value, nil
		case slices.Contains(probe.Also, *value):
			return *value, nil
		}
		return probe.Provider, nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == sqlStateUndefinedFunction {
		return "", nil
	}
	return "", err
}
