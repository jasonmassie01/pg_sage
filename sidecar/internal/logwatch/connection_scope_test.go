package logwatch

import (
	"testing"
	"time"
)

func TestClassifyConnectionRefusalByLimit(t *testing.T) {
	c := NewClassifier(ClassifierConfig{}, func(string, string, ...any) {})
	for message, scope := range map[string]string{
		"too many connections for role \"bot\"":                           "role",
		"too many connections for database \"shop\"":                      "database",
		"sorry, too many clients already":                                 "server",
		"number of requested standby connections exceeds max_wal_senders": "",
	} {
		s := c.Classify(LogEntry{Timestamp: time.Now(), Database: "shop", ErrorLevel: "FATAL",
			SQLState: "53300", Message: message})
		if scope == "" {
			if s != nil {
				t.Fatal("replication limit treated as client exhaustion")
			}
			continue
		}
		if s == nil || s.Metrics["limit_scope"] != scope || scope == "role" && s.Severity != "warning" {
			t.Fatal(message, s)
		}
	}
	if s := c.Classify(LogEntry{Timestamp: time.Now(), Database: "shop", Application: "pg_sage",
		SQLState: "53100", ErrorLevel: "ERROR", Message: "disk full"}); s == nil || s.Severity != "critical" {
		t.Fatal("missed self-write failure", s)
	}
}
