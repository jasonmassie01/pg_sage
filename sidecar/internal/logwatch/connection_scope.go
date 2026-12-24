package logwatch

import "strings"

func refusedScope(message string) string {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "max_wal_senders"):
		return ""
	case strings.Contains(lower, "for role "), strings.Contains(lower, "für rolle "):
		return "role"
	case strings.Contains(lower, "for database "), strings.Contains(lower, "für datenbank "):
		return "database"
	default:
		return "server"
	}
}
