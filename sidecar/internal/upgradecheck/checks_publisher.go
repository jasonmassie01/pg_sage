package upgradecheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const publisherSettingsSQL = Tag + `SELECT current_setting('wal_level'),
  coalesce(current_setting('effective_wal_level', true), ''),
  current_setting('max_replication_slots')::int, current_setting('max_wal_senders')::int`

// Inventory is per database. Capacity is shared across the publisher and
// can change after this observation. Never reserve a slot to probe it.
func checkPublisher(ctx context.Context, tx pgx.Tx, major int, out *Check) {
	var level, effective string
	var slots, senders int
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, publisherSettingsSQL).Scan(&level, &effective, &slots, &senders)
	})
	if err != nil {
		out.gap("Could not check publisher WAL, slot or sender limits.", err)
	} else {
		evidence := fmt.Sprintf("Publisher wal_level=%s, max_replication_slots=%d, "+
			"max_wal_senders=%d.", level, slots, senders)
		out.Reason = strings.TrimSpace(out.Reason + " " + evidence)
		if effective != "" {
			out.Reason += " Current effective_wal_level=" + effective + "."
		}
		switch {
		case level == "replica" && (major >= 19 || effective != ""):
			out.Reason += " Starting logical decoding can raise WAL volume. Verify capacity."
		case level != "logical":
			out.Status = Block
			out.Reason += " This publisher requires wal_level=logical before migration."
		}
		checkPublisherLimit(ctx, tx, out, slots, "replication slots",
			Tag+"SELECT count(*) FROM pg_catalog.pg_replication_slots")
		checkPublisherLimit(ctx, tx, out, senders, "WAL senders",
			Tag+"SELECT count(*) FROM pg_catalog.pg_stat_replication")
	}
	out.Incomplete = true
	out.Status = worst(out.Status, Unknown)
	out.Reason += " Verify headroom for initial synchronization on the publisher and " +
		"worker and replication origin capacity on the destination subscriber before cutover."
}

func checkPublisherLimit(ctx context.Context, tx pgx.Tx, out *Check,
	limit int, resource, sql string) {
	var used int
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, sql).Scan(&used)
	})
	if err != nil {
		out.gap("Could not read current use of "+resource+".", err)
	} else {
		out.Reason += fmt.Sprintf(" Observed %d of %d %s in use.", used, limit, resource)
	}
	if limit == 0 || (err == nil && used >= limit) {
		out.Status = Block
		out.Reason += " No spare " + resource + " for a new subscription."
	}
}
