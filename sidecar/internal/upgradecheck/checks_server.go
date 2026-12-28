package upgradecheck

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// checksumsDefaultMajor is the first major whose initdb enables data
// checksums by default; pg_upgrade refuses clusters that differ.
const checksumsDefaultMajor = 18

var checksumsSQL = Tag + `SELECT current_setting('data_checksums')`

// U4 compares the source setting with a freshly initialized target.
// pg_upgrade requires a match in either direction.
func checkChecksums(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	var setting string
	if err := q.QueryRow(ctx, checksumsSQL).Scan(&setting); err != nil {
		return Check{}, err
	}
	row := []Row{{"data_checksums": setting}}
	out := Check{Status: Pass, Rows: row, Total: 1}
	switch {
	case setting == "on" && in.target.Major < checksumsDefaultMajor:
		out.Status = Warn
		out.Reason = "The source has data checksums on. Use initdb --data-checksums " +
			"to retain them on PostgreSQL " + strconv.Itoa(in.target.Major) + "."
		if in.target.Method == PGUpgrade {
			out.Status = Block
			out.Reason += " pg_upgrade refuses the target's default of off for this source."
		}
	case setting == "on":
		out.Reason = "data checksums are on, as the target's initdb default is"
	case in.target.Major < checksumsDefaultMajor:
		out.Reason = "data checksums are off, and initdb of PostgreSQL " +
			strconv.Itoa(in.target.Major) + " leaves them off by default too"
	case in.target.Method == PGUpgrade:
		out.Status = Block
		out.Reason = "data checksums are off, but initdb of PostgreSQL 18 and later " +
			"enables them, and pg_upgrade refuses clusters whose checksum settings differ. " +
			"Either initialise the new cluster with initdb --no-data-checksums, or enable " +
			"checksums on the old cluster first with pg_checksums --enable while it is " +
			"stopped (it rewrites every data file)."
	default:
		out.Status = Warn
		out.Reason = "data checksums are off; a new PostgreSQL 18+ cluster has them on " +
			"by default, which a " + in.target.Method + " upgrade allows but which costs " +
			"some write throughput: decide before you initialise it."
	}
	return out, nil
}

// removedSetting is a parameter a major removed or renamed.
type removedSetting struct {
	name    string
	removed int // the first major without it
	note    string
}

// removedSettings is from each major's release notes ("Migration to
// Version N"), read 2026-11-12 and updated for 19 on 2026-12-28.
var removedSettings = []removedSetting{
	{"stats_temp_directory", 15, "removed in PostgreSQL 15 (statistics live in " +
		"shared memory)"},
	{"force_parallel_mode", 16, "renamed to debug_parallel_query in PostgreSQL 16"},
	{"vacuum_defer_cleanup_age", 16, "removed in PostgreSQL 16; use " +
		"hot_standby_feedback or a replication slot"},
	{"promote_trigger_file", 16, "removed in PostgreSQL 16; promote with pg_ctl " +
		"promote or pg_promote()"},
	{"old_snapshot_threshold", 17, "removed in PostgreSQL 17"},
	{"db_user_namespace", 17, "removed in PostgreSQL 17"},
	{"io_workers", 19, "removed in PostgreSQL 19. Remove it before startup and " +
		"review io_min_workers and io_max_workers on the target."},
	{"escape_string_warning", 19, "removed in PostgreSQL 19. Reset the setting " +
		"even when its value is on."},
}

// settingsSQL reads pg_settings.source, not pg_file_settings: managed
// providers hide the latter.
var settingsSQL = Tag + `SELECT s.name::text, s.setting::text, s.source::text,
  count(*) OVER ()
FROM pg_catalog.pg_settings s
WHERE s.name = ANY($2) AND s.source NOT IN ('default', 'override')
ORDER BY 1
LIMIT $1`

// U6: non-default settings the target no longer accepts.
func checkSettings(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	notes := map[string]string{}
	var names []string
	for _, r := range removedSettings {
		if in.src.major < r.removed && r.removed <= in.target.Major {
			notes[r.name] = r.note
			names = append(names, r.name)
		}
	}
	if in.src.major < 19 && in.target.Major >= 19 {
		return settingsFor19(ctx, q, in, names, notes)
	}
	out := Check{Status: Pass, Rows: []Row{}}
	if len(names) == 0 {
		out.Reason = fmt.Sprintf("pg_sage knows of no setting removed between "+
			"PostgreSQL %d and %d", in.src.major, in.target.Major)
		return out, nil
	}
	rows, total, err := collect(ctx, q, []string{"name", "setting", "source"}, settingsSQL,
		names)
	if err != nil {
		return Check{}, err
	}
	out.Rows, out.Total = rows, total
	out.Reason = "no removed or renamed setting is set"
	for _, r := range rows {
		r["change"] = notes[r["name"]]
	}
	if total > 0 {
		out.Status = Warn
		out.Reason = "these settings are set but the target does not accept them: remove " +
			"or rename them in the configuration (and ALTER SYSTEM/DATABASE/ROLE ... RESET) " +
			"before the new server starts"
	}
	return out, nil
}
