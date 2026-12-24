package agenttools

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// StatementText is observed SQL, never authored changes or a caller's migration.
type StatementText string

func (s StatementText) MarshalJSON() ([]byte, error) {
	safe, _ := SafeStatement(string(s))
	return json.Marshal(safe)
}

var (
	firstWords = regexp.MustCompile(`(?i)^([a-z_][a-z_0-9$]*)(?:\s+([a-z_][a-z_0-9$]*))?`)
	identifier = regexp.MustCompile(`"([^"]|"")*"`)
	sqlSpace   = regexp.MustCompile(identifier.String() + `|[[:space:]]+`)
	tagValue   = regexp.MustCompile(`^[A-Za-z0-9_./:@{}-]{1,64}$`)
	appValue   = regexp.MustCompile(`^[ A-Za-z0-9_./:@{}-]{1,64}$`)
)

const hiddenText = " (text hidden)"

// SafeStatement keeps the shape of one data statement. A utility statement
// may contain free-form text outside literals. Classify it from fixed words.
func SafeStatement(text string) (safe, kind string) {
	sql, kind := classifyStatement(text)
	switch kind {
	case "":
		return "", ""
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE":
		sql = llm.RedactLongNumbers(llm.RedactSQLLiterals(sql))
		if hasBatch(sql) {
			return "SQL" + hiddenText, "SQL"
		}
		sql = sqlSpace.ReplaceAllStringFunc(sql, func(token string) string {
			if token[0] == '"' {
				return token
			}
			return " "
		})
		return sql, kind
	default:
		return kind + hiddenText, kind
	}
}

func classifyStatement(text string) (string, string) {
	sql := strings.TrimLeft(strings.TrimSpace(llm.StripSQLComments(text)), " ;\t\n\r\v\f")
	if sql == "" {
		return "", ""
	}
	words := firstWords.FindStringSubmatch(sql)
	if len(words) > 0 {
		kind := strings.ToUpper(words[1])
		switch kind {
		case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE",
			"DO", "CALL", "SET", "COPY", "SHOW", "EXPLAIN", "GRANT", "REVOKE", "VACUUM",
			"TRUNCATE", "ANALYZE", "BEGIN", "COMMIT", "ROLLBACK", "EXECUTE", "PREPARE":
			return sql, kind
		case "ALTER", "CREATE", "DROP":
			switch object := strings.ToUpper(words[2]); object {
			case "ROLE", "USER", "TABLE", "FUNCTION", "PROCEDURE", "INDEX", "VIEW", "DATABASE", "SCHEMA":
				return sql, kind + " " + object
			}
			return sql, kind
		}
	}
	return sql, "SQL"
}

// Statements can contain semicolons in literals and quoted identifiers.
func hasBatch(sql string) bool {
	if !strings.Contains(strings.TrimSuffix(sql, ";"), ";") {
		return false
	}
	outside := identifier.ReplaceAllString(llm.RedactSQLLiterals(sql), "_")
	return strings.Contains(strings.TrimSuffix(outside, ";"), ";")
}

// DashboardStatement is for authenticated query views only.
func DashboardStatement(text string) string {
	sql, kind := classifyStatement(text)
	switch kind {
	case "DO", "CALL", "CREATE ROLE", "ALTER ROLE", "CREATE USER", "ALTER USER":
		return kind + hiddenText
	}
	if hasBatch(sql) {
		return "SQL" + hiddenText
	}
	return text
}

// SafeTag limits an attribution value read from sqlcommenter.
func SafeTag(value string) string {
	if tagValue.MatchString(value) {
		return value
	}
	return "(hidden)"
}

// SafeApplicationName allows short names containing up to three spaces.
func SafeApplicationName(value string) string {
	if appValue.MatchString(value) && strings.Count(value, " ") <= 3 {
		return value
	}
	return "(hidden)"
}

func statementTags(text string) map[string]string {
	tags := sqlast.ParseSQLCommenter(text)
	for k, v := range tags {
		tags[k] = SafeTag(v)
	}
	return tags
}
