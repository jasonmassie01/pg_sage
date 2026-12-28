package upgradecheck

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// U1: a table logical replication cannot identify rows of. Blue/green and
// logical upgrades replicate every table, and UPDATE/DELETE on such a
// table fails on the publisher; pg_upgrade copies it as it is. REPLICA
// IDENTITY FULL or USING INDEX identifies rows, so those tables pass;
// REPLICA IDENTITY NOTHING identifies none, even on a table with a
// primary key.
// Unlogged and temporary tables are not replicated; extension-owned
// tables are the extension's.
var identitySQL = Tag + `SELECT pg_catalog.format('%I.%I', n.nspname, c.relname),
  CASE c.relreplident WHEN 'd' THEN 'default' ELSE 'nothing' END,
  count(*) OVER ()
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND c.relpersistence = 'p'
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_(toast|temp_)'
  AND (c.relreplident = 'n' OR (c.relreplident = 'd'
    AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint k
      WHERE k.conrelid = c.oid AND k.contype = 'p')))
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d
    WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
      AND d.deptype = 'e')
ORDER BY 1
LIMIT $1`

func checkIdentity(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	rows, total, err := collect(ctx, q, []string{"table", "replica_identity"}, identitySQL)
	if err != nil {
		return Check{}, err
	}
	out := Check{Rows: rows, Total: total, Status: Pass,
		Reason: "every replicated table has a replica identity logical replication " +
			"can use"}
	if total == 0 {
		return out, nil
	}
	if in.target.Method == PGUpgrade {
		out.Status = Warn
		out.Reason = fmt.Sprintf("%d tables have no replica identity logical replication "+
			"can use (no primary key, or REPLICA IDENTITY NOTHING); pg_upgrade copies them "+
			"as they are, but a blue/green or logical upgrade would stop at them. Add a "+
			"primary key or set REPLICA IDENTITY.", total)
		return out, nil
	}
	out.Status = Block
	out.Reason = fmt.Sprintf("%d tables have no replica identity logical replication "+
		"can use (no primary key, or REPLICA IDENTITY NOTHING); a %s "+
		"upgrade replicates them logically and stops at its prechecks. Add a primary key, "+
		"or set REPLICA IDENTITY USING INDEX (a unique, non-null index) or FULL.", total,
		in.target.Method)
	return out, nil
}

// U3: this database's logical slots and subscriptions (each fleet member
// reports its own; slots of databases pg_sage does not monitor are not
// seen). pg_upgrade from a
// source below 17 does not carry logical slots, and from below 17 it
// does not keep a subscription's table sync state. subconninfo (which
// can hold a password) is never read.
var slotsSQL = Tag + `SELECT s.slot_name::text, coalesce(s.plugin::text, ''),
  coalesce(s.database::text, ''), count(*) OVER ()
FROM pg_catalog.pg_replication_slots s
WHERE s.slot_type = 'logical' AND s.database = current_database()
ORDER BY 1
LIMIT $1`

var subscriptionsSQL = Tag + `SELECT s.subname::text, s.subenabled::text, count(*) OVER ()
FROM pg_catalog.pg_subscription s
WHERE s.subdbid = (SELECT d.oid FROM pg_catalog.pg_database d
  WHERE d.datname = current_database())
ORDER BY 1
LIMIT $1`

func checkReplication(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	slots, nSlots, slotErr := readPart(ctx, q, []string{"slot", "plugin", "database"}, slotsSQL)
	subs, nSubs, subErr := readPart(ctx, q, []string{"subscription", "enabled"},
		subscriptionsSQL)
	for _, r := range slots {
		r["kind"] = "slot"
	}
	for _, r := range subs {
		r["kind"] = "subscription"
	}
	out := Check{Total: nSlots + nSubs, Status: Pass, Rows: sampleSources(slots, subs)}
	if out.Total > 0 {
		out.Status, out.Reason = replicationVerdict(in, nSlots, nSubs)
	}
	if out.Total > 0 && in.target.Method != PGUpgrade && (slotErr != nil || subErr != nil) {
		out.Reason = "Recreate known logical slots. Preserve each subscription's " +
			"enabled state and upstream publisher unless a move is confirmed."
	}
	if slotErr != nil {
		out.gap("Could not check logical slots in this database.", slotErr)
	}
	if subErr != nil {
		out.gap("Could not check subscriptions in this database.", subErr)
	}
	if out.Total == 0 && !out.Incomplete {
		out.Reason = "no logical slots or subscriptions"
	}
	return out, nil
}

// A local inventory cannot prove cluster-wide destination capacity or
// replication state. A subscriber need not have a local logical slot.
func replication19Prerequisites(nSlots, nSubs int) string {
	var needs string
	if nSlots > 0 {
		needs = fmt.Sprintf("Before pg_upgrade, verify that all logical slots (%d here) "+
			"are usable and drained. On the destination, confirm "+
			"wal_level is replica or logical, max_replication_slots covers the whole "+
			"source cluster, no permanent logical slots exist, and each output plugin "+
			"is installed and trusted in output_plugin_libraries.", nSlots)
	}
	if nSubs > 0 {
		if needs != "" {
			needs += " "
		}
		needs += fmt.Sprintf("For each subscription (%d here), check pg_subscription_rel "+
			"for table states i or r and pg_replication_origin for its origin. Verify "+
			"that max_active_replication_origins on the target covers "+
			"every subscription on the source cluster.", nSubs)
	}
	return needs
}

func replicationVerdict(in input, nSlots, nSubs int) (Status, string) {
	src := "PostgreSQL " + strconv.Itoa(in.src.major)
	if in.target.Method != PGUpgrade {
		return Warn, fmt.Sprintf("%d logical slots and %d subscriptions: a %s upgrade "+
			"does not move them. Plan to recreate the slots on the new primary and redirect "+
			"their consumers at switchover. Preserve each subscription's enabled state "+
			"and upstream publisher unless a move is confirmed.", nSlots, nSubs, in.target.Method)
	}
	if in.src.major >= 17 && in.src.major < 19 && in.target.Major >= 19 {
		return Unknown, replication19Prerequisites(nSlots, nSubs)
	}
	if in.src.major >= 17 {
		return Pass, fmt.Sprintf("pg_upgrade from %s carries logical slots and "+
			"subscription state when the slots have consumed all WAL and the new cluster "+
			"has wal_level=logical and at least %d max_replication_slots.", src, nSlots)
	}
	if nSlots > 0 {
		return Block, fmt.Sprintf("pg_upgrade from %s does not carry logical slots: the "+
			"%d slots disappear and their consumers lose their position. Drain and drop "+
			"them before the upgrade, recreate them after, and resync consumers.",
			src, nSlots)
	}
	return Warn, fmt.Sprintf("pg_upgrade from %s does not keep the %d subscriptions' "+
		"table sync state; refresh or recreate them after the upgrade.", src, nSubs)
}
