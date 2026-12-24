package executor

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/pgconf"
)

// Read the live values on the executor's database. An approval can be much
// older than the catalog snapshot used to propose the tuning.
const vacuumSettingsSQL = `/* pg_sage executor */
	SELECT c.reltuples::float8, COALESCE(c.reloptions, '{}'),
	       current_setting('autovacuum_vacuum_threshold'),
	       current_setting('autovacuum_vacuum_scale_factor'),
	       current_setting('autovacuum_vacuum_insert_threshold', true),
	       current_setting('autovacuum_vacuum_insert_scale_factor', true)
	FROM pg_class main
	JOIN pg_class c ON c.oid = CASE WHEN $2 THEN main.reltoastrelid ELSE main.oid END
	WHERE main.oid = to_regclass($1)`

const (
	deadBase   = "autovacuum_vacuum_threshold"
	deadFactor = "autovacuum_vacuum_scale_factor"
	insBase    = "autovacuum_vacuum_insert_threshold"
	insFactor  = "autovacuum_vacuum_insert_scale_factor"
)

func (e *Executor) admitAutovacuum(
	ctx context.Context, sql, table string, decision ActionPolicyDecision,
) error {
	stmt, ok := pgconf.ParseAlterTableReloptions(normalizeSQLText(sql))
	if !ok || stmt.Reset {
		return e.withholdMaintenance(ctx, decision, reasonCapabilityUnverified,
			"cannot identify autovacuum parameters to compare", nil)
	}
	for _, toast := range []bool{false, true} {
		changes := map[string]string{}
		for _, opt := range stmt.Options {
			key, onToast := pgconf.ReloptionBaseKey(opt.Key)
			if onToast == toast && isVacuumTrigger(key) {
				changes[key] = opt.Value
			}
		}
		if len(changes) == 0 {
			continue
		}
		count, prior, err := readVacuumSettings(ctx, e.actionDB(), table, toast)
		if err == nil {
			var later string
			later, err = delayedVacuum(count, prior, changes)
			if later != "" {
				if toast {
					table += " (TOAST)"
				}
				return e.withholdMaintenance(ctx, decision, "changed_meanwhile",
					fmt.Sprintf("%s would start cleanup later. %s", table, later), nil)
			}
		}
		if err != nil {
			return e.withholdMaintenance(ctx, decision, reasonCapabilityUnverified,
				fmt.Sprintf("compare cleanup triggers on %s: %v", table, err), err)
		}
	}
	return nil
}

func isVacuumTrigger(key string) bool {
	return key == deadBase || key == deadFactor || key == insBase || key == insFactor
}

func readVacuumSettings(ctx context.Context, q rowQuerier, table string, toast bool) (
	float64, map[string]string, error,
) {
	var count float64
	var opts []string
	var base, factor string
	var ins, scale *string
	if err := q.QueryRow(ctx, vacuumSettingsSQL, table, toast).
		Scan(&count, &opts, &base, &factor, &ins, &scale); err != nil {
		return 0, nil, fmt.Errorf("read effective autovacuum settings: %w", err)
	}
	prior := map[string]string{deadBase: base, deadFactor: factor}
	if ins != nil && scale != nil {
		prior[insBase], prior[insFactor] = *ins, *scale
	}
	for k, v := range parseReloptionArray(opts) {
		prior[k] = v
	}
	return count, prior, nil
}

// A SET can change both halves of either trigger in one statement. Compare
// the resulting trigger as a whole, independently for dead and inserted rows.
func delayedVacuum(rows float64, prior, changes map[string]string) (string, error) {
	for _, pair := range [][3]string{
		{deadBase, deadFactor, "dead"}, {insBase, insFactor, "inserted"},
	} {
		base, factor, kind := pair[0], pair[1], pair[2]
		_, changeBase := changes[base]
		_, changeFactor := changes[factor]
		if !changeBase && !changeFactor {
			continue
		}
		before, err := vacuumTrigger(prior[base], prior[factor], rows, base == insBase)
		if err != nil {
			return "", err
		}
		b, f := prior[base], prior[factor]
		if changeBase {
			b = changes[base]
		}
		if changeFactor {
			f = changes[factor]
		}
		after, err := vacuumTrigger(b, f, rows, base == insBase)
		if err != nil {
			return "", err
		}
		if after > before {
			if math.IsInf(after, 1) {
				return "The change disables cleanup triggered by inserts.", nil
			}
			return fmt.Sprintf("The trigger rises from %g to %g %s rows.",
				before, after, kind), nil
		}
	}
	return "", nil
}

func vacuumTrigger(base, factor string, rows float64, inserts bool) (float64, error) {
	b, err := strconv.ParseInt(strings.TrimSpace(base), 10, 32)
	if err != nil || b < 0 && (!inserts || b != -1) {
		return 0, fmt.Errorf("invalid autovacuum threshold %q", base)
	}
	if b == -1 {
		return math.Inf(1), nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(factor), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, fmt.Errorf("invalid autovacuum scale factor %q", factor)
	}
	// Negative reltuples means the table hasn't been analyzed yet.
	return float64(b) + f*max(rows, 0), nil
}

// A server reload or per-table adjustment can land during approval, a DDL
// slot wait, or a lease wait. Recheck with the final decision before SET.
// Rollback executes its captured prior SQL through the dedicated undo path.
func (e *Executor) executeAfterHolds(ctx context.Context, intent ActionIntent,
	decision ActionPolicyDecision) (int64, error) {
	sql := intentStatement(intent)
	if maintenanceActionType(sql) == "set_table_autovacuum" {
		if err := e.admitMaintenance(ctx, sql, decision); err != nil {
			return 0, err
		}
	}
	return intent.Execute(ctx, decision)
}
