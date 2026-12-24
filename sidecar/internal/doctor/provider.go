package doctor

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	prov "github.com/pg-sage/sidecar/internal/provider"
)

// Platform is where the database runs: Code is the spec's platform word
// (SM, RDS, AUR, GCP, AZ, NEON, SUPA, LB) or "unknown", Provider the
// sidecar's provider name, Name what a person reads.
type Platform struct {
	Code     string `json:"code"`
	Provider string `json:"provider"`
	Name     string `json:"name"`
}

var unknownPlatform = Platform{Code: "unknown", Provider: "unknown",
	Name: "unrecognised platform"}

var (
	platformRDS       = Platform{"RDS", "rds", "Amazon RDS for PostgreSQL"}
	platformAurora    = Platform{"AUR", "aurora", "Amazon Aurora PostgreSQL"}
	platformCloudSQL  = Platform{"GCP", "cloud-sql", "Google Cloud SQL for PostgreSQL"}
	platformAlloyDB   = Platform{"GCP", "alloydb", "Google AlloyDB"}
	platformAzure     = Platform{"AZ", "azure", "Azure Database for PostgreSQL"}
	platformHorizonDB = Platform{"AZ", prov.HorizonDB, "Azure HorizonDB"}
	platformNeon      = Platform{"NEON", "neon", "Neon"}
	platformSupabase  = Platform{"SUPA", "supabase", "Supabase"}
	platformLakebase  = Platform{"LB", "lakebase", "Databricks Lakebase"}
	platformSelf      = Platform{"SM", "self-managed", "your own server (no cloud service found)"}
)

// roleMarkers are the admin roles each managed platform creates, most
// specific first.
var roleMarkers = []struct {
	role     string
	platform Platform
}{
	{"alloydbsuperuser", platformAlloyDB},
	{"cloudsqlsuperuser", platformCloudSQL},
	{"azure_pg_admin", platformAzure},
	{"neon_superuser", platformNeon},
	{"supabase_admin", platformSupabase},
	{"databricks_superuser", platformLakebase},
	{"rds_superuser", platformRDS},
}

// ProviderFacts are the endpoint, known managed roles, provider-specific
// catalog markers and the connected role's superuser status.
type ProviderFacts struct {
	Host      string
	Roles     []string
	Aurora    bool
	HorizonDB bool
	Superuser bool
}

// DetectProvider names the platform from the facts. A managed admin role
// or host decides; a real superuser with neither is self-managed, since no
// managed service grants one. Anything else is unknown.
func DetectProvider(f ProviderFacts) Platform {
	// HorizonDB and Flexible Server may expose the same Azure admin role.
	if prov.IsHorizonDBHost(f.Host) {
		return platformHorizonDB
	}
	if f.Aurora {
		return platformAurora
	}
	if f.HorizonDB {
		return platformHorizonDB
	}
	for _, m := range roleMarkers {
		if slices.Contains(f.Roles, m.role) {
			return m.platform
		}
	}
	if p, ok := platformFromHost(f.Host); ok {
		return p
	}
	if f.Superuser {
		return platformSelf
	}
	return unknownPlatform
}

// platformFromHost recognises the providers' official endpoint names. A
// name with URL or whitespace characters is not trusted.
func platformFromHost(host string) (Platform, bool) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || strings.ContainsAny(host, "/:@\\ \t\r\n") {
		return Platform{}, false
	}
	if name := prov.Hosted(host); name != "" {
		if name == "azure-cosmos" {
			return platformAzure, true
		}
		return runtimePlatform(name), true
	}
	switch {
	case strings.HasSuffix(host, ".rds.amazonaws.com") && strings.Contains(host, ".cluster-"):
		return platformAurora, true
	case strings.HasSuffix(host, ".rds.amazonaws.com"):
		return platformRDS, true
	}
	return Platform{}, false
}

// readPlatform uses the same host and SQL probes as the runtime. The
// caller already established that the database is reachable.
func readPlatform(ctx context.Context, pool *pgxpool.Pool) Platform {
	if pool == nil {
		return unknownPlatform
	}
	host := pool.Config().ConnConfig.Host
	// Keep Cosmos distinct in the report. AWS endpoints still require SQL
	// confirmation so a cluster nickname cannot displace an Aurora probe.
	if name := prov.Hosted(host); name == "azure-cosmos" {
		return runtimePlatform(name)
	} else if name != "" {
		return DetectProvider(ProviderFacts{Host: host})
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	name, err := prov.ProbeOnce(qctx, pool, prov.ProbeTimeout)
	if err != nil {
		return unknownPlatform
	}
	return runtimePlatform(name)
}

func runtimePlatform(name string) Platform {
	if name == "azure-cosmos" {
		return Platform{"AZ", name, "Azure Cosmos DB for PostgreSQL"}
	}
	for _, p := range []Platform{platformSelf, platformAurora, platformHorizonDB} {
		if name == p.Provider {
			return p
		}
	}
	for _, m := range roleMarkers {
		if m.platform.Provider == name {
			return m.platform
		}
	}
	return unknownPlatform
}

// providerCheck passes for a recognised platform.
func providerCheck(p Platform) Check {
	c := Check{ID: IDProvider, Title: titleProvider}
	if p.Code == unknownPlatform.Code {
		c.Status = StatusUnknown
		c.Detail = "Could not finish checking which service runs this database."
		c.Fix = "set postgres.provider (fleet: databases[].provider), e.g. rds, cloud-sql, " +
			"neon or self-managed, when detection cannot tell"
		return c
	}
	c.Status = StatusPass
	c.Detail = p.Name + " (" + p.Code + ")"
	return c
}
