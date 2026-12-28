package migration

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// A green lock annotation needs a positive, representable PostgreSQL wait.
// Restrict accepted values to literal integer milliseconds or quoted integer
// durations. Anything less certain keeps the warning. Never return the raw SQL.
var (
	timeoutAssignment = regexp.MustCompile(`(?i)^SET(?:\s+(LOCAL|SESSION))?` +
		`(?:\s+lock_timeout|\s*"lock_timeout")\s*(?:=|TO\b)\s*` +
		`(?:([0-9]+)|'([0-9]+)\s*(ms|s|min|h|d)?')$`)
	timeoutChange = regexp.MustCompile(`(?i)^(?:(?:SET(?:\s+(?:LOCAL|SESSION))?|RESET)` +
		`(?:\s+lock_timeout\b|\s*"lock_timeout"))`)
	resetAll   = regexp.MustCompile(`(?i)^(?:RESET|DISCARD)\s+ALL$`)
	localSet   = regexp.MustCompile(`(?i)^SET\s+LOCAL\b`)
	changePath = regexp.MustCompile(`(?i)^(?:SET(?:\s+(?:LOCAL|SESSION))?|RESET)` +
		`(?:\s+(?:search_path|schema|role|session\s+authorization)\b|\s*"search_path")`)
	callConfig    = regexp.MustCompile(`(?i)\bset_config"?\s*\(`)
	opaqueCommand = regexp.MustCompile(`(?i)^(?:CALL|DO|EXECUTE)\b`)
	saveCommand   = regexp.MustCompile(`(?i)^(SAVEPOINT|RELEASE(?:\s+SAVEPOINT)?|` +
		`ROLLBACK(?:\s+(?:WORK|TRANSACTION))?\s+TO(?:\s+SAVEPOINT)?)\s*` +
		`("(?:[^"]|"")+"|[\pL\pM\pN_$]+)$`)
	tempTable = regexp.MustCompile(`(?i)^CREATE\s+(?:(?:LOCAL|GLOBAL)\s+)?` +
		`TEMP(?:ORARY)?\s+TABLE\b`)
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

type waitState struct {
	changes                  []catalogDelta
	session, active          bool
	pathChanged, sessionPath bool
}

type waitSavepoint struct {
	name  string
	state waitState
}

type timeoutScope struct {
	waitState
	before        waitState
	inTransaction bool
	saves         []waitSavepoint
}

// A SET is transactional, SET LOCAL ends at commit, and duplicate savepoint
// names refer to the most recent entry. Opaque commands can change session state.
func (s *timeoutScope) observe(stmt, raw string) {
	switch {
	case resetAll.MatchString(stmt):
		s.clearSettings()
	case timeoutChange.MatchString(stmt):
		s.set(stmt, raw)
	case changePath.MatchString(stmt), tempTable.MatchString(stmt):
		if !localSet.MatchString(stmt) {
			s.sessionPath = true
		}
		s.pathChanged = true
	case opaqueCommand.MatchString(stmt), callConfig.MatchString(stmt):
		s.clearSettings()
	case s.inTransaction && saveCommand.MatchString(stmt):
		s.savepoint(saveCommand.FindStringSubmatch(stmt))
	default:
		s.transaction(stmt)
	}
}

func (s *timeoutScope) transaction(stmt string) {
	word, _, _ := strings.Cut(stmt, " ")
	switch strings.ToUpper(word) {
	case "BEGIN", "START":
		if !s.inTransaction {
			s.inTransaction, s.before = true, s.waitState
		}
		return
	case "COMMIT", "END":
		s.active, s.pathChanged = s.session, s.sessionPath
	case "ABORT", "ROLLBACK":
		if strings.Contains(strings.ToUpper(stmt), " TO") {
			// Never treat a partially understood rollback-to as transaction end.
			s.clearSettings()
			return
		}
		if s.inTransaction {
			s.waitState = s.before
		}
	case "PREPARE":
		if !strings.HasPrefix(strings.ToUpper(stmt), "PREPARE TRANSACTION ") {
			return
		}
		s.clearSettings()
	default:
		return
	}
	s.inTransaction = strings.HasSuffix(strings.ToUpper(stmt), " AND CHAIN")
	s.before, s.saves = s.waitState, nil
}

func (s *timeoutScope) savepoint(m []string) {
	name := scriptIdentifier(m[2])
	if strings.EqualFold(m[1], "SAVEPOINT") {
		s.saves = append(s.saves, waitSavepoint{name, s.waitState})
		return
	}
	for i := len(s.saves) - 1; i >= 0; i-- {
		if s.saves[i].name != name {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(m[1]), "ROLLBACK") {
			s.waitState = s.saves[i].state
			s.saves = s.saves[:i+1]
		} else {
			s.saves = s.saves[:i]
		}
		return
	}
	s.clearSettings()
}

func (s *timeoutScope) clearSettings() {
	s.session, s.active = false, false
	s.pathChanged, s.sessionPath = true, true
}

// PostgreSQL folds ASCII only, then clips identifiers at a UTF-8 boundary.
func scriptIdentifier(token string) string {
	name := sqlident.Unquote(token)
	if len(name) <= 63 {
		return name
	}
	for i := 63; i > 0; i-- {
		if name[i]&0xc0 != 0x80 {
			return name[:i]
		}
	}
	return ""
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

func (s *timeoutScope) set(stmt, raw string) {
	bounded := positiveTimeout(timeoutAssignment.FindStringSubmatch(timeoutSQL(raw)))
	if strings.HasSuffix(strings.ToUpper(stmt), " FROM CURRENT") {
		bounded = s.active
	}
	// DEFAULT and unproven values change only the active value of SET LOCAL.
	if localSet.MatchString(stmt) {
		if s.inTransaction {
			s.active = bounded
		}
		return
	}
	s.session, s.active = bounded, bounded
}

// Walk the same SQL tokens used for redaction. The original span is consulted
// only for timeout scope, because both '0' and '1s' become the same placeholder.
func walkClassifiedSQL(sql string, visit func(string, waitState)) bool {
	var clean strings.Builder
	var scope timeoutScope
	closed := true
	start := 0
	emit := func(end int) {
		stmt := strings.TrimSpace(clean.String())
		clean.Reset()
		if stmt != "" {
			stmt = collapseWhitespace(stmt)
			normalized := matchWhitespace(stmt)
			scope.observe(normalized, sql[start:end])
			visit(stmt, scope.waitState)
			scope.recordChanges(normalized)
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
