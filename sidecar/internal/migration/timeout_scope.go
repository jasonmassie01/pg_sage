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
	opaqueCommand = regexp.MustCompile(`(?i)^(?:CALL|DO|EXECUTE)\b`)
	timeoutUnit   = map[string]int64{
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
	changes                   []*catalogDelta
	session, active           bool
	pathChanged, sessionPath  bool
	readOnly, defaultReadOnly bool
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
func (s *timeoutScope) observe(stmt, raw string, t scriptTokens) {
	switch {
	case s.setting(t, raw):
		return
	// UESCAPE may be part of a savepoint name. Handle it before calls
	// so that an unknown name cannot leave an older snapshot visible.
	case s.inTransaction && s.savepoint(t):
		return
	case opaqueCommand.MatchString(stmt), t.configCall():
		s.clearSettings()
	default:
		s.transaction(stmt)
	}
}

// A quoted identifier is one token. An escaped function name may denote
// set_config even if the original spelling does not include that text.
func (t scriptTokens) configCall() bool {
	for i, word := range t {
		switch word {
		case "set_config", `"set_config"`:
			if i+1 < len(t) && t[i+1] == "(" {
				return true
			}
		case "u":
			if i+3 < len(t) && t[i+1] == "&" && t[i+2][0] == '"' &&
				(t[i+3] == "(" || t[i+3] == "uescape") {
				return true
			}
		}
	}
	return false
}

// Determine the scope before decoding the value. Unknown spellings may clear
// evidence for this transaction without changing the session at commit.
func (s *timeoutScope) setting(t scriptTokens, raw string) bool {
	if t.take("reset", "all") || t.take("discard", "all") {
		s.clearSettings()
		return true
	}
	if !t.take("set") && !t.take("reset") {
		return false
	}
	local := t.take("local")
	t.take("session")
	if t.take("u", "&") {
		s.active, s.pathChanged = false, true
		if !local {
			s.clearSettings()
		}
		return true
	}
	name := strings.ToLower(t.name())
	switch name {
	case "transaction":
		if s.inTransaction {
			s.readOnly = t.readMode(s.readOnly)
		}
	case "characteristics", "default_transaction_read_only", "transaction_read_only":
		s.accessSetting(name, t, raw, local)
	case "lock_timeout":
		bounded := positiveTimeout(timeoutAssignment.FindStringSubmatch(timeoutSQL(raw)))
		if t.take("from", "current") && len(t) == 0 {
			bounded = s.active
		}
		if !local {
			s.session = bounded
		}
		if !local || s.inTransaction {
			s.active = bounded
		}
	case "search_path", "schema", "role", "session_authorization", "authorization":
		s.pathChanged = true
		if !local {
			s.sessionPath = true
		}
	}
	return true
}

// Transaction characteristics are inherited by AND CHAIN. Session defaults
// affect the next transaction, not the one that is already in progress.
func (t scriptTokens) readMode(fallback bool) bool {
	if t.containsClause("read", "only") {
		return true
	}
	return fallback && !t.containsClause("read", "write")
}

var explicitWrite = regexp.MustCompile(
	`(?i)(?:=|\bTO\s+)\s*(?:off|false|no|0|'(?:off|false|no|0)')$`)

func (s *timeoutScope) accessSetting(name string, t scriptTokens, raw string, local bool) {
	mode := !explicitWrite.MatchString(timeoutSQL(raw))
	if name == "transaction_read_only" {
		s.readOnly = mode
		return
	}
	if name == "characteristics" {
		if !t.take("as", "transaction") {
			return
		}
		mode = t.readMode(s.defaultReadOnly)
	}
	if !local {
		s.defaultReadOnly = mode
		if !s.inTransaction {
			s.readOnly = mode
		}
	}
}

func (s *timeoutScope) transaction(stmt string) {
	mode := s.readOnly
	word, _, _ := strings.Cut(stmt, " ")
	switch strings.ToUpper(word) {
	case "BEGIN", "START":
		if !s.inTransaction {
			s.inTransaction, s.before = true, s.waitState
			s.readOnly = scriptWords(stmt).readMode(s.defaultReadOnly)
		}
		return
	case "COMMIT", "END":
		s.active, s.pathChanged = s.session, s.sessionPath
	case "ABORT", "ROLLBACK":
		if strings.Contains(strings.ToUpper(stmt), " TO") {
			// An ambiguous rollback cannot identify a safe snapshot.
			s.saves = nil
			s.mark(scriptRelation{}, staleRelation)
			s.clearSettings()
			return
		}
		if s.inTransaction {
			s.waitState = s.before
		}
	case "PREPARE":
		words := scriptWords(stmt)
		if !words.take("prepare", "transaction") {
			return
		}
		s.clearSettings()
	default:
		return
	}
	s.inTransaction = strings.HasSuffix(strings.ToUpper(stmt), " AND CHAIN")
	s.readOnly = s.defaultReadOnly
	s.before, s.saves = s.waitState, nil
	if s.inTransaction {
		s.readOnly = mode
	}
}

// Consume complete keywords. ROLLBACK TO savepointa must restore savepointa,
// even when a savepoint called a exists in the same transaction.
func (s *timeoutScope) savepoint(t scriptTokens) bool {
	var create, rollback bool
	switch {
	case t.take("savepoint"):
		create = true
	case t.take("release"):
		// RELEASE and ROLLBACK TO both allow the name savepoint.
	case t.take("rollback"):
		if !t.take("work") {
			t.take("transaction")
		}
		if !t.take("to") {
			return false
		}
		rollback = true
	default:
		return false
	}
	if !create && len(t) > 1 {
		t.take("savepoint")
	}
	name := t.name()
	if name == "" || len(t) != 0 {
		return s.unknownSavepoint(rollback)
	}
	if create {
		s.saves = append(s.saves, waitSavepoint{name, s.waitState})
		return true
	}
	for i := len(s.saves) - 1; i >= 0; i-- {
		if s.saves[i].name != name {
			continue
		}
		if rollback {
			s.waitState = s.saves[i].state
			s.saves = s.saves[:i+1]
		} else {
			s.saves = s.saves[:i]
		}
		return true
	}
	return s.unknownSavepoint(rollback)
}

func (s *timeoutScope) unknownSavepoint(rollback bool) bool {
	s.saves = nil
	s.clearSettings()
	if rollback {
		s.mark(scriptRelation{}, staleRelation)
	}
	return true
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
	return trimSQL(clean.String())
}

// Walk the same SQL tokens used for redaction. The original span is consulted
// only for timeout scope, because both '0' and '1s' become the same placeholder.
func walkClassifiedSQL(sql string,
	visit func(string, waitState, scriptTokens, bool) *refreshRelation,
) bool {
	var clean strings.Builder
	var scope timeoutScope
	closed := true
	start := 0
	emit := func(end int) {
		stmt := trimSQL(clean.String())
		clean.Reset()
		if stmt != "" {
			stmt = collapseWhitespace(stmt)
			normalized := matchWhitespace(stmt)
			words := scriptWords(normalized)
			scope.observe(normalized, sql[start:end], words)
			// Reuse an exact target. The generic name reader would treat a
			// database qualifier or Unicode escape as a change to many views.
			refresh := visit(stmt, scope.waitState, words, scope.inTransaction)
			if refresh != nil && refresh.table != "" {
				scope.mark(refresh.scriptRelation, staleRows)
			} else {
				scope.recordChanges(normalized, words)
			}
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
