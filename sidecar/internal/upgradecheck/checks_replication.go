package upgradecheck

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// U1 checks two independent risks. A missing identity is a planning
// concern even before publication. FULL can also conflict with the
// columns sent by a publication the source already has.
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
			"Check for a missing primary key or REPLICA IDENTITY NOTHING. "
	}
	if affected > 0 {
		reason += "Publication columns conflict with FULL on " + plural(affected, "table") + ". " +
			"Review the listed operations and which columns the receiver needs. "
	}
	return reason + impact +
		" If a publication includes UPDATE or DELETE, those writes can fail on the publisher " +
		"even when INSERT succeeds. Test the intended publication and row identity on a copy."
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
	slots, nSlots, err := collect(ctx, q, []string{"slot", "plugin", "database"}, slotsSQL)
	if err != nil {
		return Check{}, err
	}
	subs, nSubs, err := collect(ctx, q, []string{"subscription", "enabled"},
		subscriptionsSQL)
	if err != nil {
		return Check{}, err
	}
	out := Check{Total: nSlots + nSubs, Status: Pass,
		Reason: "no logical slots or subscriptions"}
	for _, r := range slots {
		r["kind"] = "slot"
		out.Rows = append(out.Rows, r)
	}
	for _, r := range subs {
		r["kind"] = "subscription"
		if len(out.Rows) < MaxRows {
			out.Rows = append(out.Rows, r)
		}
	}
	if out.Total == 0 {
		return out, nil
	}
	out.Status, out.Reason = replicationVerdict(in, nSlots, nSubs)
	return out, nil
}

func replicationVerdict(in input, nSlots, nSubs int) (Status, string) {
	src := "PostgreSQL " + strconv.Itoa(in.src.major)
	if in.target.Method != PGUpgrade {
		return Warn, fmt.Sprintf("%d logical slots and %d subscriptions: a %s upgrade "+
			"does not move them; recreate the slots on the new primary and repoint "+
			"consumers and subscriptions at switchover.", nSlots, nSubs, in.target.Method)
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
