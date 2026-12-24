package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/store"
)

// dropCheckTimeout bounds the reads at a click and after a drop. The latter
// must not be cut short by the statement's own deadline.
const dropCheckTimeout = 10 * time.Second

// indexDrop is one index drop through Apply: what goes, what stays, and
// whether the copy that was to stay was lost while the drop ran.
type indexDrop struct {
	e         *Executor
	statement string
	target    string // the index as the statement names it
	drop      indexFacts
	keep      indexFacts // zero: no copy is needed
	// proven: the caller proved that keep does the work of drop.
	unused bool
	proven bool
	lost   string // why the dropped index must come back; "" when it need not
}

// indexDropHooks are the drop check's test seams.
type indexDropHooks struct {
	// beforeCheck runs in the drop's session before the last check.
	beforeCheck func(context.Context) error
	// beforeDrop runs between the last check and the statement.
	beforeDrop func(context.Context) error
}

type indexDropKey struct{}

// indexDropFrom is the checked drop ctx runs, nil for any other statement.
func indexDropFrom(ctx context.Context) *indexDrop {
	d, _ := ctx.Value(indexDropKey{}).(*indexDrop)
	return d
}

// planIndexDrop checks the index drop sql of a finding of category with
// detail and resolves the copy it keeps; nil when sql drops no index.
func (e *Executor) planIndexDrop(ctx context.Context, sql, category string,
	detail map[string]any) (*indexDrop, error) {
	if !isDropActionSQL(sql) {
		return nil, nil
	}
	if e == nil || e.pool == nil {
		return nil, errors.New("checking the index drop requires a database connection")
	}
	target, ok := droppedIndexTarget(sql)
	if !ok {
		return nil, refuseDrop("pg_sage cannot tell which index this statement removes.")
	}
	d := &indexDrop{e: e, statement: sql, target: target, unused: category == "unused_index"}
	oid, err := indexOIDOn(ctx, e.actionDB(), target)
	if err != nil {
		return nil, err
	}
	parts := splitQualifiedIdentifier(target)
	gone := &IndexDropRefusal{missing: true,
		Sentence: fmt.Sprintf("`%s` no longer exists.", parts[len(parts)-1])}
	if oid == 0 {
		return nil, gone
	}
	facts, err := readDropTableFacts(ctx, e.actionDB(), oid)
	if err != nil {
		return nil, err
	}
	if d.drop, ok = factsOf(facts, oid); !ok {
		return nil, gone
	}
	if d.keep, err = chooseKept(facts, d.drop, category, detail); err != nil {
		return nil, err
	}
	if err := CheckIndexDrop(ctx, e.actionDB(), d.drop.OID, d.keep.OID); err != nil {
		return nil, err
	}
	return d, e.checkNotKept(ctx, e.controlDB(), d.drop)
}

func indexOIDOn(ctx context.Context, q rowQuerier, name string) (uint32, error) {
	var oid int64
	if err := q.QueryRow(ctx, `/* pg_sage executor */ SELECT COALESCE((SELECT i.indexrelid
		FROM pg_catalog.pg_index i WHERE i.indexrelid = pg_catalog.to_regclass($1))::bigint, 0)`,
		name).Scan(&oid); err != nil {
		return 0, fmt.Errorf("look up index %s: %w", name, err)
	}
	return uint32(oid), nil
}

// keptElsewhereSQL finds a drop that relied on index $1 and is still being
// checked: a watched action, a replacement being judged, or a drop that ran
// (its index is gone) and is not in the ledger yet.
const keptElsewhereSQL = `/* pg_sage executor */ SELECT COALESCE((SELECT x.statement FROM (
  SELECT a.sql_executed AS statement FROM sage.action_log a
   WHERE a.outcome IN ` + monitorableOutcomes + `
     AND a.before_state ->> 'kept_index_oid' = $1
  UNION ALL SELECT t.operation FROM sage.execution_attempt t
   WHERE t.state IN ('indeterminate', 'executed_but_unrecorded')
     AND t.pre_state ->> 'kept_index_oid' = $1
     AND pg_catalog.to_regclass(t.pre_state #>> '{effect_target,object}') IS NULL
  UNION ALL SELECT r.drop_sql FROM sage.index_replace r
   WHERE r.new_index_oid::text = $1 AND r.verify_phase IN ('judging', 'watch')) x
  LIMIT 1), '')`

// checkNotKept refuses to drop an index that an earlier drop relies on
// until the check of that drop has ended.
func (e *Executor) checkNotKept(ctx context.Context, q rowQuerier, drop indexFacts) error {
	var statement string
	if err := q.QueryRow(ctx, keptElsewhereSQL, fmt.Sprint(drop.OID)).
		Scan(&statement); err != nil {
		return fmt.Errorf("check whether %s was kept for another drop: %w", drop.Name, err)
	}
	if statement == "" {
		return nil
	}
	name := "another index"
	if target, ok := droppedIndexTarget(statement); ok {
		parts := splitQualifiedIdentifier(target)
		name = "`" + parts[len(parts)-1] + "`"
	}
	return refuseDrop("%s was kept when %s was removed, and pg_sage is still checking that "+
		"change.", drop.quoted(), name)
}

// undoOr records the live definition under the pinned search path for every
// drop. Other actions keep their supplied undo.
func (d *indexDrop) undoOr(ctx context.Context, rollbackSQL string) (string, error) {
	if d == nil {
		return rollbackSQL, nil
	}
	def, err := pinnedIndexDefinition(ctx, d.e.actionDB(), d.target)
	if err != nil {
		return "", fmt.Errorf("capture the undo of %q: %w", d.statement, err)
	}
	if def == "" {
		return "", refuseDrop("The definition of %s is missing. It stays.", d.drop.quoted())
	}
	return def + ";", nil
}

// begin records the kept copy in state, the action's before_state, and
// returns the context the drop runs in. A nil drop changes nothing.
func (d *indexDrop) begin(ctx context.Context, state map[string]any) context.Context {
	if d == nil {
		return ctx
	}
	if d.keep.OID != 0 && state != nil {
		state["kept_index"], state["kept_index_oid"] = d.keep.qualified(), int64(d.keep.OID)
	}
	return context.WithValue(ctx, indexDropKey{}, d)
}

// option makes the statement run inside d.around.
func (d *indexDrop) option() DDLOption {
	return func(o *ddlOpts) { o.around = d.around }
}

// around drops the index in its own session: it checks again, runs the drop
// and reads the kept copy once more. The action's lease covers the table, so
// no other index drop of pg_sage runs on it meanwhile.
func (d *indexDrop) around(ctx context.Context, conn topLevelSession, run func() error) error {
	if err := runHook(ctx, d.e.indexDropHooks.beforeCheck); err != nil {
		return err
	}
	if err := d.recheck(ctx, conn); err != nil {
		var refusal *IndexDropRefusal
		if errors.As(err, &refusal) {
			refusal.Late = true
		}
		return err
	}
	if err := runHook(ctx, d.e.indexDropHooks.beforeDrop); err != nil {
		return err
	}
	if err := run(); err != nil {
		return err
	}
	d.lost = d.keptLost(ctx, conn)
	return nil
}

// recheck repeats the check in the session that drops: the statement still
// names the same index, and both indexes are still what they were.
func (d *indexDrop) recheck(ctx context.Context, conn topLevelSession) error {
	oid, err := indexOIDOn(ctx, conn, d.target)
	if err != nil {
		return err
	}
	if oid == 0 {
		return refuseDrop("%s no longer exists.", d.drop.quoted())
	}
	if oid != d.drop.OID {
		return refuseDrop("%s is another index now.", d.drop.quoted())
	}
	if d.unused {
		name := d.drop.qualified()
		if reason := d.e.checkUnusedOn(ctx, conn, name); reason != "" {
			return unusedEvidenceError(name, reason)
		}
	}
	if err := d.recheckKept(ctx, conn); err != nil {
		return err
	}
	// The action identity may not read the ledger, and without one the pool
	// can have no third connection beside the lease and this session.
	var ledger rowQuerier = conn
	if d.e.actionPool != nil {
		ledger = d.e.controlDB()
	}
	return d.e.checkNotKept(ctx, ledger, d.drop)
}

func (d *indexDrop) recheckKept(ctx context.Context, conn topLevelSession) error {
	if d.keep.OID == 0 {
		return CheckIndexDrop(ctx, conn, d.drop.OID, 0)
	}
	facts, err := readDropTableFacts(ctx, conn, d.drop.OID)
	if err != nil {
		return err
	}
	drop, ok := factsOf(facts, d.drop.OID)
	if !ok {
		return refuseDrop("%s no longer exists.", d.drop.quoted())
	}
	keep, ok := factsOf(facts, d.keep.OID)
	switch {
	case !ok:
		return keptGone(d.keep.quoted())
	case keep.qualified() != d.keep.qualified():
		return refuseDrop("%s was the copy to keep, and it has another name now.",
			d.keep.quoted())
	case d.proven && (!keep.usable() || keep.Changing):
		return refuseDrop("%s was the copy to keep, and it cannot be used now.", keep.quoted())
	case d.proven:
		return checkDroppable(drop, keep)
	}
	return checkCopy(drop, keep)
}

// keptLost looks at the kept copy after the drop and says why it no longer
// replaces the dropped index, or "". A copy that cannot be read counts as
// lost: building a spare index back does no harm.
func (d *indexDrop) keptLost(ctx context.Context, conn topLevelSession) string {
	if d.keep.OID == 0 {
		return ""
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropCheckTimeout)
	defer cancel()
	facts, err := readDropTableFacts(clean, conn, d.keep.OID)
	if err != nil {
		return fmt.Sprintf("%s was the copy to keep, and pg_sage could not see it after the "+
			"change.", d.keep.quoted())
	}
	keep, ok := factsOf(facts, d.keep.OID)
	switch {
	case !ok:
		return keptGone(d.keep.quoted()).Error()
	case keep.Changing || !keep.usable() || keep.qualified() != d.keep.qualified() ||
		(!d.proven && !covers(keep, d.drop)) ||
		(d.drop.Valid && d.drop.Unique && !sameUniqueRule(d.drop, keep)):
		return fmt.Sprintf("%s was the copy to keep, and it cannot do the work now.",
			d.keep.quoted())
	}
	return ""
}

// ErrDropUndone reports a drop that ran and was taken back, because the
// copy to keep disappeared at the same moment.
var ErrDropUndone = errors.New("the kept copy disappeared during the drop")

// DropUndoneError is one such drop and what became of its undo.
type DropUndoneError struct{ Sentence string }

func (x *DropUndoneError) Error() string        { return x.Sentence }
func (x *DropUndoneError) Is(target error) bool { return target == ErrDropUndone }

// lostCopyError leaves Apply when the kept copy was lost while the drop
// ran. The undo waits until the action has given its lease and connection
// back: a default pool has two connections, and the build needs both.
type lostCopyError struct {
	drop        *indexDrop
	actionID    int64
	rollbackSQL string
}

func (x *lostCopyError) Error() string { return x.drop.lost }

// lostCopy is the lostCopyError of a finished action, nil when none is due.
func (d *indexDrop) lostCopy(actionID int64, rollbackSQL string) error {
	if d == nil || d.lost == "" || actionID <= 0 {
		return nil
	}
	return &lostCopyError{drop: d, actionID: actionID, rollbackSQL: rollbackSQL}
}

// undoLostDrop builds the dropped index back when err says that its kept
// copy was lost, with the drop's recorded restore, as a regression does. It
// returns what became of it, and any other err as it is.
func (e *Executor) undoLostDrop(ctx context.Context, err error, slotHeld bool) error {
	var x *lostCopyError
	if !errors.As(err, &x) {
		return err
	}
	// The drop's deadline is not the build's: its own statement timeout is.
	ctx = context.WithoutCancel(ctx)
	d := x.drop
	e.logFn("executor", "action %d: %s Building %s back.", x.actionID, d.lost, d.drop.quoted())
	cfg := e.actionRollbackConfig(x.actionID, d.statement)
	cfg.recoveryReason = d.lost
	if slotHeld {
		cfg.Acquire = nil
	}
	rollbackRegressedAction(ctx, e.pool, x.actionID,
		storedRollbackSQL(d.statement, x.rollbackSQL), cfg, e.logFn)
	rec, err := e.loadDropRecord(ctx, x.actionID)
	if err != nil {
		return fmt.Errorf("%s Read the undo of action %d: %w", d.lost, x.actionID, err)
	}
	after := fmt.Sprintf("pg_sage built %s back.", d.drop.quoted())
	if rec.outcome != "rolled_back" {
		after = fmt.Sprintf("pg_sage could not build %s back. Look at action %d.",
			d.drop.quoted(), x.actionID)
	}
	e.logFn("executor", "action %d: %s", x.actionID, after)
	return &DropUndoneError{Sentence: d.lost + " " + after}
}

// checkReplacedIndex checks the old index of a replacement and that no
// earlier drop relies on it. That the new index does its work is proven by
// checkOldIndex and checkForeignKeys.
func (e *Executor) checkReplacedIndex(ctx context.Context, rec *indexReplaceRecord) (
	[]indexFacts, indexFacts, error) {
	facts, err := readDropTableFacts(ctx, e.actionDB(), uint32(rec.OldOID))
	if err != nil {
		return nil, indexFacts{}, err
	}
	old, ok := factsOf(facts, uint32(rec.OldOID))
	if !ok {
		return nil, old, fmt.Errorf("%w: %s no longer exists", ErrReplaceIdentityChanged,
			rec.Plan.OldIndex)
	}
	if err := checkDroppable(old, indexFacts{}); err != nil {
		return nil, old, err
	}
	return facts, old, e.checkNotKept(ctx, e.controlDB(), old)
}

// dropReplaced drops the old index of a replacement with the same check in
// its session as any other index drop. A new index lost at that moment
// leaves the replacement open: the next cycle sees it and restores the old.
func (e *Executor) dropReplaced(ctx context.Context, rec *indexReplaceRecord,
	decision ActionPolicyDecision) error {
	facts, old, err := e.checkReplacedIndex(ctx, rec)
	if err != nil {
		return err
	}
	sql := rec.Plan.DropSQL
	d := &indexDrop{e: e, statement: sql, target: rec.Plan.OldIndex, drop: old, proven: true}
	var ok bool
	if d.keep, ok = factsOf(facts, uint32(rec.NewOID)); !ok {
		return refuseDrop("The new index on %s is gone, so %s stays.", rec.Plan.Table,
			old.quoted())
	}
	if err := ExecConcurrently(ctx, e.actionDB(), sql, e.ddlTimeout(),
		e.lockOption(sql, decision), d.option()); err != nil {
		return err
	}
	if d.lost != "" {
		return fmt.Errorf("%w: %s", ErrIndeterminate, d.lost)
	}
	return nil
}

// indexDropRefused reports a finding's index drop that the catalog no
// longer supports, before it is asked or run. A failed read refuses too. An
// index that is already gone is left to the queue's own hygiene here; the
// check before the statement refuses it.
func (e *Executor) indexDropRefused(ctx context.Context, f analyzer.Finding) bool {
	_, err := e.planIndexDrop(ctx, f.RecommendedSQL, f.Category, f.Detail)
	var refusal *IndexDropRefusal
	if err == nil || (errors.As(err, &refusal) && (refusal.missing || refusal.privilege)) {
		return false
	}
	e.logFn("executor", "not dropping %s: %v", f.ObjectIdentifier, err)
	return true
}

// CheckQueuedIndexDrop checks a pending index drop at the moment a person
// approves it. Unavailable evidence must never count as permission to drop.
func (e *Executor) CheckQueuedIndexDrop(ctx context.Context, a store.QueuedAction) error {
	if a.Status != "pending" || a.RevertsActionID != nil ||
		isRecoveryOrReplace(a) || !isDropActionSQL(a.ProposedSQL) {
		return nil
	}
	if e == nil || e.pool == nil {
		return errors.New("an index drop requires a live database check")
	}
	check, cancel := context.WithTimeout(ctx, dropCheckTimeout)
	defer cancel()
	var category, detail string
	err := e.pool.QueryRow(check, `/* pg_sage executor */ SELECT category,
		COALESCE(detail, '{}'::jsonb)::text FROM sage.findings WHERE id = $1`, a.FindingID).
		Scan(&category, &detail)
	if err == nil {
		_, err = e.planIndexDrop(check, a.ProposedSQL, category, detailMap([]byte(detail)))
	}
	if err != nil && !errors.Is(err, ErrIndexDropRefused) {
		return fmt.Errorf("check the index drop before approval: %w", err)
	}
	return err
}
