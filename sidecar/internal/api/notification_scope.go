package api

import (
	"net/http"
	"sort"

	"github.com/pg-sage/sidecar/internal/fleet"
)

func notificationDatabases(managers []*fleet.DatabaseManager) []string {
	var names []string
	if len(managers) > 0 && managers[0] != nil {
		for _, row := range managers[0].FleetStatus().Databases {
			names = append(names, row.Name)
		}
	}
	sort.Strings(names)
	return append([]string{}, names...)
}

func validNotificationScope(w http.ResponseWriter, dbs []string, managers []*fleet.DatabaseManager) bool {
	if len(dbs) == 0 {
		return true
	}
	seen := make(map[string]bool)
	for _, db := range dbs {
		if db == "" || db == "all" || seen[db] || len(managers) == 0 || managers[0] == nil ||
			managers[0].GetInstance(db) == nil {
			deny(w, "Choose each monitored database once. Check the names and try again.", 400)
			return false
		}
		seen[db] = true
	}
	return true
}
