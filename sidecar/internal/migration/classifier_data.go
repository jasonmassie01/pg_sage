package migration

import (
	"strconv"
	"strings"
	"unicode/utf8"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Recognize column grants and explicit grantors for risk review. The
// executor's separate, narrower allowlist never consults this decision.
func (m astMapper) grant(s *pg.GrantStmt) ([]DDLClassification, bool) {
	if m.major < 14 || s.GetTargtype() != pg.GrantTargetType_ACL_TARGET_OBJECT ||
		s.GetObjtype() != pg.ObjectType_OBJECT_TABLE || len(s.GetObjects()) != 1 {
		return nil, false
	}
	table := s.GetObjects()[0].GetRangeVar()
	if table == nil || table.GetCatalogname() != "" {
		return nil, false
	}
	columns := false
	for _, node := range s.GetPrivileges() {
		priv := node.GetAccessPriv()
		hasCols := len(priv.GetCols()) > 0
		columns = columns || hasCols
		switch priv.GetPrivName() {
		case "select", "update", "insert", "references", "":
		case "delete", "truncate", "trigger", "maintain":
			if hasCols || (priv.GetPrivName() == "maintain" && m.major < 17) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	if s.GetGrantor() == nil && !columns {
		return nil, false
	}
	r := m.rule("acl_change", table)
	if s.GetGrantor() != nil {
		if m.major >= 19 {
			r.SafeAlternative += " Check inherited privileges and revocations for that grantor."
		} else {
			r.SafeAlternative += " The grantor must be the current user on this version."
		}
	}
	return []DDLClassification{r}, true
}

func (m astMapper) conflictNothing(s *pg.InsertStmt) ([]DDLClassification, bool) {
	if m.major < 14 || s.GetWithClause() != nil || s.GetRelation() == nil ||
		s.GetOnConflictClause().GetAction() != pg.OnConflictAction_ONCONFLICT_NOTHING ||
		(m.major < 18 && len(s.GetReturningClause().GetOptions()) > 0) {
		return nil, false
	}
	return []DDLClassification{m.rule("dml_conflict_nothing", s.GetRelation())}, true
}

func (m astMapper) copyOperation(s *pg.CopyStmt, jsonOutput bool) ([]DDLClassification, bool) {
	if m.major < 14 || s.GetIsProgram() || s.GetFilename() != "" || s.GetWhereClause() != nil {
		return nil, false
	}
	if q := s.GetQuery(); q != nil {
		if s.GetIsFrom() || !plainCopySelect(q) {
			return nil, false
		}
	} else if s.GetRelation() == nil {
		return nil, false
	}
	opts := make(map[string]*pg.Node)
	for _, node := range s.GetOptions() {
		o := node.GetDefElem()
		key := o.GetDefname()
		if _, dup := opts[key]; dup {
			return nil, false
		}
		opts[key] = o.GetArg()
	}
	var conversion copyOptions
	if !conversion.valid(opts, m.major, s.GetIsFrom(), jsonOutput) {
		return nil, false
	}
	if !s.GetIsFrom() {
		return []DDLClassification{m.rule("copy_output", s.GetRelation())}, true
	}
	c := m.rule("copy_input", s.GetRelation())
	// Keep the existing general warning for forms outside the advice reader.
	if m.major > 19 || s.GetRelation().GetCatalogname() != "" || strings.ContainsAny(m.stmt, "'\x00") {
		if conversion.limit != 0 || conversion.verbosity != "" {
			return nil, false
		}
	} else if conversion.mode == "ignore" || conversion.mode == "set_null" {
		c.Description = conversion.effect()
	}
	return []DDLClassification{c}, true
}

func plainCopySelect(n *pg.Node) bool {
	if n.GetSelectStmt() == nil {
		return false
	}
	return walkMessages(n.ProtoReflect(), func(msg protoreflect.Message) bool {
		switch x := msg.Interface().(type) {
		case *pg.InsertStmt, *pg.UpdateStmt, *pg.DeleteStmt, *pg.MergeStmt:
			return false
		case *pg.SelectStmt:
			return x.GetIntoClause() == nil && len(x.GetLockingClause()) == 0
		}
		return true
	})
}

type copyOptions struct {
	mode, verbosity string
	limit           int64
}

func (o *copyOptions) valid(opts map[string]*pg.Node, major int, from, jsonOutput bool) bool {
	format := "text"
	if arg, ok := opts["format"]; ok {
		format = strings.ToLower(asciiOption(arg.GetString_().GetSval()))
		if format != "text" && format != "csv" && format != "binary" && format != "json" {
			return false
		}
	}
	if jsonOutput {
		if format != "csv" {
			return false
		}
		format = "json"
	}
	if format == "json" && (major < 19 || from) {
		return false
	}
	for key, arg := range opts {
		switch key {
		case "format":
		case "header":
			if !copyHeader(arg, format, major, from) {
				return false
			}
		case "on_error", "log_verbosity", "reject_limit":
			if !from || major < 17 || format == "binary" || !o.take(key, arg, major) {
				return false
			}
		case "force_array":
			if format != "json" || !copyBoolean(arg) {
				return false
			}
		default:
			return false
		}
	}
	// PostgreSQL accepts a reject limit only when skipping rows.
	return o.mode == "ignore" || (o.limit == 0 && (o.verbosity == "" || o.mode == "set_null"))
}

// PostgreSQL option words and keywords are ASCII. Go also folds some
// non-ASCII letters onto ASCII. Never use that wider comparison for SQL.
func asciiOption(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return ""
		}
	}
	return s
}

func (o *copyOptions) take(key string, arg *pg.Node, major int) bool {
	value := strings.ToLower(asciiOption(arg.GetString_().GetSval()))
	switch key {
	case "on_error":
		o.mode = value
		return value == "ignore" || value == "stop" || (major >= 19 && value == "set_null")
	case "log_verbosity":
		o.verbosity = value
		return value == "verbose" || (major >= 18 && value == "silent")
	case "reject_limit":
		var ok bool
		o.limit, ok = copyLimit(arg)
		return major >= 18 && ok
	}
	return false
}

// The parser stores integers outside int32 as decimal text in a Float
// node. Parsing that text directly keeps every digit of a bigint limit.
func copyLimit(arg *pg.Node) (int64, bool) {
	if n := arg.GetInteger(); n != nil {
		return int64(n.GetIval()), n.GetIval() > 0
	}
	value, err := strconv.ParseInt(arg.GetFloat().GetFval(), 10, 64)
	return value, err == nil && value > 0
}

func (o copyOptions) effect() string {
	text := "ON_ERROR IGNORE can skip entire rows with conversion errors."
	if o.mode == "set_null" {
		text = "ON_ERROR SET_NULL can replace invalid fields with NULL and keep the row."
	}
	if o.verbosity == "silent" {
		text += " LOG_VERBOSITY SILENT suppresses conversion notices."
	}
	if o.limit > 0 {
		n := strconv.FormatInt(o.limit, 10)
		end := " rows are rejected."
		if o.limit == 1 {
			end = " row is rejected."
		}
		text += " REJECT_LIMIT " + n + " aborts the load if more than " + n + end
	}
	return text + " A missing field or a constraint violation can still stop the load."
}

func copyHeader(arg *pg.Node, format string, major int, from bool) bool {
	if format == "binary" || format == "json" || (major < 15 && format != "csv") {
		return false
	}
	if n := arg.GetInteger(); n != nil && from && major >= 19 {
		return n.GetIval() >= 0
	}
	if strings.EqualFold(arg.GetString_().GetSval(), "match") {
		return major >= 15 && from
	}
	return copyBoolean(arg)
}

func copyBoolean(arg *pg.Node) bool {
	if arg == nil || arg.GetBoolean() != nil {
		return true
	}
	if n := arg.GetInteger(); n != nil {
		return n.GetIval() == 0 || n.GetIval() == 1
	}
	switch strings.ToLower(asciiOption(arg.GetString_().GetSval())) {
	case "on", "off", "true", "false", "yes", "no", "0", "1":
		return true
	}
	return false
}
