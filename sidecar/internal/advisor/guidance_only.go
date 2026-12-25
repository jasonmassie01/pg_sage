package advisor

import (
	"maps"
	"strings"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/managedparam"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/provider"
)

// A guidance-only profile must never retain an executable settings change,
// even if a previous review already converted it to provider or database scope.
func transformGuidanceOnly(findings []analyzer.Finding, platform string) []analyzer.Finding {
	out := make([]analyzer.Finding, 0, len(findings))
	for _, f := range findings {
		sql := strings.TrimSpace(f.RecommendedSQL)
		_, managed := f.Detail[managedparam.DetailKey]
		if !managed && !isSettingChange(sql) && !isSettingChange(f.RollbackSQL) {
			out = append(out, f)
			continue
		}
		name := extractSettingName(sql)
		if db, ok := pgconf.ParseAlterDatabase(sql); ok {
			name = db.Name
		}
		f.Detail = maps.Clone(f.Detail)
		delete(f.Detail, managedparam.DetailKey)
		delete(f.Detail, analyzer.DetailApprovalRequired)
		f.RecommendedSQL, f.RollbackSQL, f.ActionRisk = "", "", ""
		f.Severity = "info"
		f.Recommendation += settingGuidance(platform, name)
		out = append(out, f)
	}
	return out
}

func settingGuidance(platform, name string) string {
	if platform == provider.AzureCosmos {
		if name == "" {
			name = "<param>"
		}
		return " (Note: Azure Cosmos DB for PostgreSQL server parameters " +
			"are guidance-only: set " + name + " with `az cosmosdb postgres configuration " +
			"coordinator update --name " + name + " --value <value>`; ALTER SYSTEM is " +
			"unavailable.)"
	}
	if name == "" {
		name = "this setting"
	}
	if platform == provider.HorizonDB {
		return " Azure HorizonDB settings are guidance-only. Check whether " + name +
			" is editable in a custom parameter group for the target compute pool."
	}
	return " Review " + name + " with your provider. Settings are guidance-only."
}

// Include malformed changes and RESET ALL even when no single name parses.
func isSettingChange(sql string) bool {
	words := strings.Fields(sql)
	return len(words) >= 2 && strings.EqualFold(words[0], "ALTER") &&
		(strings.EqualFold(words[1], "SYSTEM") || strings.EqualFold(words[1], "DATABASE"))
}
