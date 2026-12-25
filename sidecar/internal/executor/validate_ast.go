package executor

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/budget"
	"github.com/pg-sage/sidecar/internal/extstats"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// executorASTRules hands the executor allowlists to the parse-tree layer.
var executorASTRules = sqlast.Rules{
	SystemParam:   pgconf.ExecutableGUC,
	DatabaseParam: pgconf.ExecutableGUC,
	RoleParam:     isRoleBudgetSetting,
	// The catalog-free half of the role budget rule: postgres, pg_ and
	// provider administration roles. pg_sage's own role and superusers
	// are refused at run time (role_budget_exec.go), with the catalog.
	RoleConnectionLimit: func(role string) bool {
		return budget.RefusedRole(role, "", false) == nil
	},
	ProtectedSchema: isProtectedExecutorSchema,
	Reloption: func(key, value string, reset bool) bool {
		opt := pgconf.Reloption{Key: key, Value: value}
		return pgconf.CheckExecutableReloption(opt, reset) == nil
	},
	StatisticsName: extstats.OwnName,
}

// astValidationAvailable is swapped only by AssumeASTValidationForTests.
var astValidationAvailable = sqlast.Available

// ASTValidationAvailable reports whether this build carries the
// libpg_query parse-tree layer (cgo builds only). Without it the gate sends
// unattended mutations to operator approval.
func ASTValidationAvailable() bool { return astValidationAvailable() }

// AssumeASTValidationForTests makes the gate treat this build as having the
// parse-tree layer, so tests of unattended execution also run in local
// builds without a C compiler. Call it from TestMain, or from the main
// package's file built only with the e2e tag sage_e2e_assume_sqlast; SQL
// checks are unchanged (Check is still a no-op without cgo). Never call it
// in production code.
func AssumeASTValidationForTests() {
	astValidationAvailable = func() bool { return true }
}

// libpg_query v6 has PostgreSQL 17's grammar. ONLY became available for
// ANALYZE in 18. Permit exactly one schema-qualified name in this form.
// The AST receives the same target and checks it as an ANALYZE. Approval,
// admission, execution and evidence always retain the original SQL.
var analyzeOnlyParent = regexp.MustCompile(`(?i)^ANALYZE ONLY (` + migrationIdentifier +
	`)\.(` + migrationIdentifier + `);?$`)

// checkParseTree is the second validation layer: SQL the text rules
// accepted must also have an allowed parse-tree structure.
func checkParseTree(sql string) error {
	if strings.HasPrefix(strings.ToUpper(sql), "ANALYZE") {
		words := relationTokens(sql)
		if len(words) >= 2 && strings.EqualFold(words[1], "ONLY") {
			match := analyzeOnlyParent.FindStringSubmatch(sql)
			if match == nil || isProtectedExecutorSchema(match[1]) {
				return fmt.Errorf("%w: ANALYZE ONLY requires one qualified parent", ErrDisallowedSQL)
			}
			sql = "ANALYZE " + match[1] + "." + match[2]
		}
	}
	if err := sqlast.Check(sql, executorASTRules); err != nil {
		return fmt.Errorf("%w: %w", ErrDisallowedSQL, err)
	}
	return nil
}
