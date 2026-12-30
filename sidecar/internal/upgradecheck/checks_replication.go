package upgradecheck

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// U1: a table logical replication cannot identify rows of. Blue/green and
// logical upgrades replicate every table, and UPDATE/DELETE on such a
// table can fail on the publisher. pg_upgrade can still copy the rows.
// A separate publication read checks for incompatible columns under FULL.
// REPLICA IDENTITY NOTHING identifies none, even on a table with a
// primary key. PostgreSQL can keep relreplident='i' even after its
// selected index disappears. A different primary key does not take over.
// Unlogged and temporary tables are not replicated; extension-owned
// tables are the extension's.
var identitySQL = Tag + `SELECT pg_catalog.format('%I.%I', n.nspname, c.relname),
  CASE WHEN c.relreplident = 'i' THEN 'missing index'
       WHEN c.relreplident = 'n' THEN 'nothing'
       WHEN EXISTS (SELECT FROM pg_catalog.pg_index k
          WHERE k.indrelid = c.oid AND k.indisprimary AND NOT k.indimmediate)
         THEN 'deferrable primary key'
       ELSE 'default' END,
  count(*) OVER ()
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND c.relpersistence = 'p'
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_(toast|temp_)'
  AND (c.relreplident = 'n' OR (c.relreplident IN ('d','i') AND NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid
      AND ((c.relreplident = 'd' AND i.indisprimary)
        OR (c.relreplident = 'i' AND i.indisreplident))
      AND i.indisvalid AND i.indisready AND i.indislive AND i.indisunique
      AND i.indimmediate AND i.indpred IS NULL AND i.indexprs IS NULL)))
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d
    WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
      AND d.deptype = 'e')
ORDER BY 1
LIMIT $1`

func checkIdentity(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	base, missing, baseErr := readPart(ctx, q, []string{"table", "replica_identity"}, identitySQL)
	var published []Row
	var affected int
	var pubErr error
	if in.src.major >= 15 {
		cols := []string{"table", "replica_identity", "cause"}
		published, affected, pubErr = readPart(ctx, q, cols, fullPublicationSQL(in.src.major))
	}
	out := Check{Rows: sampleSources(base, published), Total: missing + affected, Status: Pass}
	if out.Total > 0 {
		out.Status = Block
		impact := "This plan needs to replicate updates and deletes."
		if in.target.Method == PGUpgrade {
			out.Status = Warn
			impact = "pg_upgrade can copy the data as is."
		}
		if affected > 0 {
			out.Title = "Publisher writes at risk"
		}
		out.Reason = publisherAdvice(missing, affected, impact)
	}
	if baseErr != nil {
		out.gap("Could not check table identities. Verify them on a copy.", baseErr)
	}
	if pubErr != nil {
		out.gap("Could not check FULL against publication columns. Review them on a copy.", pubErr)
	}
	if out.Status == Pass {
		out.Reason = "No replica identity issue found on the tables checked."
	}
	return out, nil
}

func publisherAdvice(missing, affected int, impact string) string {
	var reason string
	if missing > 0 {
		reason = "No usable replica identity on " + plural(missing, "table") + ". " +
			identityAdvice + " "
	}
	if affected > 0 {
		reason += "Publication columns conflict with FULL on " + plural(affected, "table") + ". " +
			"Review the listed operations and which columns the receiver needs. "
	}
	return reason + impact +
		" If a publication includes UPDATE or DELETE, those writes can fail on the publisher " +
		"even when INSERT succeeds. Test the intended publication and row identity on a copy."
}

const identityAdvice = "Check for REPLICA IDENTITY NOTHING or a missing identity index. " +
	"DEFAULT requires a valid nondeferrable primary key. Alternatives include " +
	"USING INDEX with an immediate, unique non-null key or FULL."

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
		// Transfer capability does not establish that all origin, sync and
		// cluster-wide slot prerequisites were met for this destination.
		if out.Status == Pass {
			out.Status = Unknown
			if nSlots > 0 {
				out.Reason += " " + pluginTrustCheck
			}
		}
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
	if in.target.Method == Logical || in.target.Method == BlueGreen {
		checkPublisher(ctx, q, in.src.major, &out)
	} else if out.Total == 0 && !out.Incomplete {
		out.Reason = "no logical slots or subscriptions"
	}
	return out, nil
}

// Some earlier patch releases may lack this target setting.
const pluginTrustCheck = "Verify plugin trust in output_plugin_libraries if available " +
	"on the destination."

// A local inventory cannot prove cluster-wide destination capacity or
// replication state. A subscriber need not have a local logical slot.
func replicationPrerequisites(target, nSlots, nSubs int) string {
	var needs string
	if nSlots > 0 && target < 19 {
		needs = fmt.Sprintf("PG17 supports logical slot transfer. Verify that slots are "+
			"usable and drained and the target has wal_level=logical, the output plugins, "+
			"no permanent logical slots and capacity for all source slots (at least %d "+
			"max_replication_slots for this database alone).", nSlots)
	} else if nSlots > 0 {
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
		capacity := "the target's replication origin capacity"
		if target >= 18 {
			capacity = "max_active_replication_origins on the target"
		}
		needs += fmt.Sprintf("For each subscription (%d here), check pg_subscription_rel "+
			"for table states i or r and pg_replication_origin for its origin. Verify "+
			"that %s covers every subscription on the source cluster.", nSubs, capacity)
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
	if in.src.major >= 17 {
		needs := replicationPrerequisites(in.target.Major, nSlots, nSubs)
		if in.target.Major >= 19 {
			return Unknown, needs
		}
		return Pass, needs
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
