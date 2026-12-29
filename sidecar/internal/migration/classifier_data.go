package migration

import (
	"strings"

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
	if !copyShape(opts, m.major, s.GetIsFrom(), jsonOutput) {
		return nil, false
	}
	id := "copy_output"
	if s.GetIsFrom() {
		id = "copy_input"
	}
	return []DDLClassification{m.rule(id, s.GetRelation())}, true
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

func copyShape(opts map[string]*pg.Node, major int, from, jsonOutput bool) bool {
	format := "text"
	if arg, ok := opts["format"]; ok {
		format = strings.ToLower(arg.GetString_().GetSval())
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
		case "on_error":
			action := strings.ToLower(arg.GetString_().GetSval())
			if !from || major < 17 || format == "binary" ||
				(action != "ignore" && action != "stop" && !(major >= 19 && action == "set_null")) {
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
	return true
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
	switch strings.ToLower(arg.GetString_().GetSval()) {
	case "on", "off", "true", "false", "yes", "no", "0", "1":
		return true
	}
	return false
}
