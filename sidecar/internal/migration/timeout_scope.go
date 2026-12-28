package migration

import (
	"regexp"
	"strconv"
	"strings"
)

// A green lock annotation needs a positive, representable PostgreSQL wait.
// Restrict accepted values to literal integer milliseconds or quoted integer
// durations. Anything less certain keeps the warning. Never return the raw SQL.
var (
	timeoutAssignment = regexp.MustCompile(`(?i)^SET\s+(?:(LOCAL|SESSION)\s+)?` +
		`"?lock_timeout"?\s*(?:=|TO\b)\s*(?:([0-9]+)|'([0-9]+)\s*(ms|s|min|h|d)?')$`)
	timeoutChange = regexp.MustCompile(`(?i)^(?:SET\s+(?:(?:LOCAL|SESSION)\s+)?` +
		`"?lock_timeout\b|RESET\s+(?:"?lock_timeout\b|ALL\b)|DISCARD\s+ALL\b)`)
	timeoutUnit = map[string]int64{
		"": 1, "ms": 1, "s": 1000, "min": 60000, "h": 3600000, "d": 86400000,
	}
)

func positiveTimeout(match []string) bool {
	if match == nil {
		return false
	}
	n, err := strconv.ParseInt(match[2]+match[3], 10, 32)
	scale, known := timeoutUnit[match[4]]
	return known && err == nil && n > 0 && n*scale <= 2147483647
}

// Only claim a local setting inside a transaction. On an ambiguous transition
// forget protection instead of assuming a prior wait bound is still effective.
type timeoutScope struct {
	inTransaction   bool
	session, active bool
}

func (s *timeoutScope) observe(stmt, raw string) {
	fields := strings.Fields(stmt)
	if len(fields) == 0 {
		return
	}
	switch strings.ToUpper(fields[0]) {
	case "BEGIN", "START":
		s.inTransaction = true
	case "COMMIT", "END":
		s.inTransaction = false
		s.active = s.session
	case "ABORT", "ROLLBACK", "PREPARE":
		*s = timeoutScope{}
	default:
		if timeoutChange.MatchString(stmt) {
			s.set(raw)
		} else if strings.Contains(strings.ToLower(stmt), "set_config") {
			s.active, s.session = false, false
		}
	}
}

// A comment separates tokens, even with no space on either side. Read the
// original number or duration only here, before sending the sanitized text on.
func timeoutSQL(raw string) string {
	var clean strings.Builder
	for i := 0; i < len(raw); {
		next, token, ok := scanToken(raw, i)
		if !ok {
			return ""
		}
		if token == " " {
			clean.WriteByte(' ')
		} else {
			clean.WriteString(raw[i:next])
		}
		i = next
	}
	return strings.TrimSpace(clean.String())
}

func (s *timeoutScope) set(raw string) {
	match := timeoutAssignment.FindStringSubmatch(timeoutSQL(raw))
	bounded := positiveTimeout(match)
	if match != nil && strings.EqualFold(match[1], "LOCAL") {
		s.active = bounded && s.inTransaction
		return
	}
	s.session, s.active = bounded, bounded
}

// Walk the same SQL tokens used for redaction. The original span is consulted
// only for timeout scope, because both '0' and '1s' become the same placeholder.
func walkClassifiedSQL(sql string, visit func(string, bool)) bool {
	var clean strings.Builder
	var scope timeoutScope
	closed := true
	start := 0
	emit := func(end int) {
		stmt := strings.TrimSpace(clean.String())
		clean.Reset()
		if stmt != "" {
			stmt = collapseWhitespace(stmt)
			scope.observe(stmt, sql[start:end])
			visit(stmt, scope.active)
		}
	}
	for i := 0; i < len(sql); {
		next, token, ok := scanToken(sql, i)
		closed = closed && ok
		if token == ";" {
			emit(i)
			start = next
		} else {
			clean.WriteString(token)
		}
		i = next
	}
	emit(len(sql))
	return closed
}
