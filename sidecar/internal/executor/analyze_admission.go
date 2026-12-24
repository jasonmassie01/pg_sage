package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

var errAnalyzeGuard = errors.New("ANALYZE needs a fresh maintenance check")

// An approved single-table action must never expand to a database, descendants,
// a second relation or a partial statistics refresh. Preserve quoted punctuation.
func analyzeRelation(sql string) string {
	tokens := relationTokens(normalizeSQLText(sql))
	if len(tokens) < 2 || !strings.EqualFold(tokens[0], "ANALYZE") {
		return ""
	}
	if tokens[len(tokens)-1] == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	if len(tokens) == 3 && (strings.EqualFold(tokens[1], "VERBOSE") ||
		strings.EqualFold(tokens[1], "ONLY")) {
		tokens = tokens[1:]
	}
	if len(tokens) != 2 || isRelationPunct(tokens[1]) {
		return ""
	}
	return tokens[1]
}

// SingleAnalyze checks the same single-target grammar used at admission.
func SingleAnalyze(sql string) bool {
	return analyzeRelation(sql) != ""
}

func matchesStorage(detail map[string]any, node uint32, parent bool) bool {
	partitioned, _ := detail["analyze_parent"].(bool)
	if parent != partitioned {
		return false
	}
	if !parent {
		return matchesAnalyzeOID(detail["analyze_node"], node)
	}
	value := detail["analyze_node"]
	return node == 0 && (value == uint32(0) || value == float64(0) || value == json.Number("0"))
}

func matchesAnalyzeOID(raw any, oid uint32) bool {
	switch v := raw.(type) {
	case uint32:
		return v == oid && v > 0
	case float64:
		return v == float64(oid) && v > 0
	case json.Number:
		id, err := strconv.ParseUint(string(v), 10, 32)
		return err == nil && id == uint64(oid) && id > 0
	}
	return false
}

func matchesAnalyzeIdentity(detail map[string]any, a analyzeAdmission) bool {
	id, hasID := detail["analyze_relid"]
	db, hasDB := detail["analyze_dbid"]
	_, hasNode := detail["analyze_node"]
	// Older single-table recommendations had only a relation OID or no snapshot.
	// New plans bind all three fields. Never admit a partial physical snapshot.
	if !hasDB && !hasNode {
		return !hasID || matchesAnalyzeOID(id, a.Relation)
	}
	return matchesAnalyzeOID(id, a.Relation) && matchesAnalyzeOID(db, a.Database) &&
		matchesStorage(detail, a.Node, a.Parent)
}

// Sample under the acting role. MAINTAIN exists only on PostgreSQL 17+.
// pg_table_size includes TOAST. The server decides schema and identifier case.
// Only the relation name is supplied by the statement. The rest is live catalog data.
const analyzeTableSQL = `/* pg_sage executor */
SELECT d.oid, c.oid, c.relfilenode, n.nspname, c.relname,
       c.relpersistence <> 't' AND NOT c.relisshared AND c.relispopulated AND (
         (c.relkind='r' AND NOT EXISTS (
           SELECT FROM pg_catalog.pg_inherits WHERE inhparent=c.oid))
         OR c.relkind IN ('m','p')),
       c.relkind='p',
       r.rolsuper OR pg_catalog.pg_has_role(current_user, d.datdba, 'USAGE')
         OR pg_catalog.pg_has_role(current_user, c.relowner, 'USAGE')
         OR CASE WHEN current_setting('server_version_num')::int >= 170000
            THEN pg_catalog.has_table_privilege(c.oid,'MAINTAIN')
              OR pg_catalog.pg_has_role('pg_maintain', 'USAGE') ELSE false END,
       current_setting('server_version_num')::int,
       CASE WHEN c.relkind='p' THEN COALESCE((SELECT pg_catalog.sum(
            pg_catalog.pg_table_size(t.relid)) FROM pg_catalog.pg_partition_tree(c.oid) t),
            0)::bigint ELSE pg_catalog.pg_table_size(c.oid) END,
       current_setting('track_counts')::boolean
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
JOIN pg_catalog.pg_database d ON d.datname=current_database()
JOIN pg_catalog.pg_roles r ON r.rolname=current_user
WHERE c.oid=pg_catalog.to_regclass($1)
  AND cardinality(pg_catalog.parse_ident($1))=2`

type analyzeTarget struct {
	Database uint32 `json:"database_oid"`
	Relation uint32 `json:"table_oid"`
	Node     uint32 `json:"relfilenode"`
}

type analyzeAdmission struct {
	analyzeTarget
	Parent  bool   `json:"partitioned_parent,omitempty"`
	Version int    `json:"-"`
	Name    string `json:"-"`
	Label   string `json:"-"`
	Bytes   int64  `json:"size_bytes"`
}

func exceedsAnalyzeSize(bytes, limitMB int64) bool {
	return limitMB > 0 && bytes > 0 && (bytes-1)/(1<<20) >= limitMB
}

func readAnalyzeTable(ctx context.Context, q rowQuerier, name string,
	limitMB int64) (analyzeAdmission, error) {
	var a analyzeAdmission
	var schema, table string
	var single, allowed, counts bool
	var version int
	err := q.QueryRow(ctx, analyzeTableSQL, name).Scan(
		&a.Database, &a.Relation, &a.Node, &schema, &table, &single, &a.Parent, &allowed,
		&version, &a.Bytes, &counts)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return a, fmt.Errorf("%w: check one existing schema-qualified table", errTargetChanged)
	case err != nil:
		return a, fmt.Errorf("check the ANALYZE target and action role: %w", err)
	case !single:
		return a, fmt.Errorf("%w: review each regular or leaf table separately", errAnalyzeGuard)
	case !allowed:
		need := "ask a table or database owner to review this table"
		if version >= maintainMinVersion {
			need = "ask the owner to review MAINTAIN on this table for the action role"
		}
		return a, fmt.Errorf("%w: %s", ErrMaintenancePrivilegeMissing, need)
	case !counts:
		return a, fmt.Errorf("%w: track_counts is off, so completion cannot be verified",
			errAnalyzeGuard)
	case exceedsAnalyzeSize(a.Bytes, limitMB):
		return a, fmt.Errorf("%w: live table size %d bytes exceeds %d MiB",
			errAnalyzeGuard, a.Bytes, limitMB)
	}
	a.Version = version
	a.Name = pgx.Identifier{schema, table}.Sanitize()
	a.Label = schema + "." + table
	return a, nil
}

// Admit only after policy approval, before taking a recommendation claim.
// The transaction repeats this check after any semaphore wait.
func (e *Executor) admitAnalyze(ctx context.Context, sql, obj string, detail map[string]any,
	d ActionPolicyDecision) (*analyzeAdmission, error) {
	if !isAnalyzeStatement(sql) {
		return nil, nil
	}
	a, err := e.analyzeAdmission(ctx, sql, obj, detail)
	if err == nil {
		return &a, nil
	}
	reason := reasonCapabilityUnverified
	message := "Cannot check ANALYZE on this table. Check the action role and catalog access."
	switch {
	case errors.Is(err, ErrMaintenancePrivilegeMissing):
		reason, message = reasonCapabilityMissing, err.Error()
	case errors.Is(err, errAnalyzeGuard), errors.Is(err, errTargetChanged):
		message = err.Error()
	}
	return nil, e.withholdMaintenance(ctx, d, reason, message, err)
}

func (e *Executor) analyzeAdmission(ctx context.Context, sql, obj string,
	detail map[string]any) (analyzeAdmission, error) {
	name := analyzeRelation(sql)
	cfg, _, _ := e.policySnapshot()
	if name == "" || obj == "" || cfg == nil || e.actionDB() == nil {
		return analyzeAdmission{}, fmt.Errorf("%w: check one schema-qualified table "+
			"with a configured action connection", errAnalyzeGuard)
	}
	tc := cfg.Tuner
	if sz, ok := detail["size_mb"].(int64); ok && tc.AnalyzeMaxTableMB > 0 &&
		sz > tc.AnalyzeMaxTableMB {
		return analyzeAdmission{}, fmt.Errorf("%w: reported size above limit", errAnalyzeGuard)
	}
	a, err := readAnalyzeTable(ctx, e.actionDB(), name, tc.AnalyzeMaxTableMB)
	if err != nil {
		return a, err
	}
	only := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "ANALYZE ONLY ")
	if a.Parent {
		upgrade, ok := ctx.Value(upgradePlanKey{}).(upgradeStep)
		if !ok || !upgrade.target.Parent || only != (a.Version >= 180000) {
			return a, fmt.Errorf("%w: refresh this partition tree through its plan", errAnalyzeGuard)
		}
	} else if only {
		return a, errAnalyzeGuard
	}
	if !matchesAnalyzeIdentity(detail, a) {
		return a, fmt.Errorf("%w: refresh this finding before ANALYZE", errTargetChanged)
	}
	if checkAnalyzeCooldown(e.analyzeKey(a), tc.AnalyzeCooldownMinutes) {
		return a, fmt.Errorf("%w: this table is in cooldown for %d minutes",
			errAnalyzeGuard, tc.AnalyzeCooldownMinutes)
	}
	return a, e.analyzeHistory(ctx, a, tc.AnalyzeCooldownMinutes)
}

// The custodian's gate authorizes the declared target. A maintenance
// statement cannot be routed under a different object's approval.
func (r *custodianRun) prepareAnalyze(ctx context.Context, d ActionPolicyDecision,
	before map[string]any) error {
	e, proposal := r.executor, r.proposal
	read, cancel := e.approvalStage(ctx, d)
	defer cancel()
	obj := r.finding.ObjectIdentifier
	a, err := e.admitAnalyze(read, proposal.SQL, obj, proposal.Evidence, d)
	if err != nil {
		return err
	}
	same := obj == a.Name || obj == analyzeRelation(proposal.SQL) ||
		(obj == a.Label && strings.Count(obj, ".") == 1)
	if len(proposal.TargetObjects) != 1 || !same {
		return e.withholdMaintenance(read, d, reasonCapabilityUnverified,
			"ANALYZE does not match the declared table. Review the target.", errTargetChanged)
	}
	before["analyze_admission"] = *a
	e.predictAction(read, proposal.SQL, proposal.Evidence, before)
	return nil
}
