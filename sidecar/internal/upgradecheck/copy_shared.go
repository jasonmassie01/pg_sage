package upgradecheck

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// readCopyShared uses only the opening snapshot verified by the caller.
// Always identify all three checks, even if a lost snapshot stops the scan.
func readCopyShared(ctx context.Context, tx pgx.Tx, major int) []Check {
	out := []Check{
		{ID: "shared_objects", Title: "Shared names and encodings", Status: Pass, Rows: []Row{}},
		{ID: "startup_settings", Title: "Startup settings for 19", Status: Pass, Rows: []Row{}},
		{ID: "checksums", Title: "Match the source data checksums", Status: Pass, Rows: []Row{}},
	}
	var stop error
	for i := range out {
		c := &out[i]
		switch {
		case ctx == nil || tx == nil || major < 14 || major > 18:
			c.gap("Repeat on a verified PostgreSQL 14 through 18 source snapshot.", nil)
		case stop != nil || ctx.Err() != nil:
			c.gap("The shared scan stopped early. Repeat it on a stable source copy.", nil)
		case c.ID == "shared_objects":
			stop = readCopyObjects(ctx, tx, c)
		case c.ID == "startup_settings":
			stop = readCopyStartup(ctx, tx, major, c)
		case c.ID == "checksums":
			readCopyChecksums(ctx, tx, c)
		}
	}
	return out
}

func readCopyObjects(ctx context.Context, tx pgx.Tx, c *Check) error {
	var groups [][]Row
	var stop error
	for _, risk := range []objectRisk{
		{"encoding", encodings19SQL,
			"Plan a dump and restore for databases using MULE_INTERNAL."},
		{"database", databaseNames19SQL, "Remove line breaks from database names."},
		{"tablespace", tablespaceNames19SQL, "Remove line breaks from tablespace names."},
	} {
		if ctx.Err() != nil {
			c.gap(risk.readFailure(), ctx.Err())
			stop = ctx.Err()
			break
		}
		rows, total, err := readPart(ctx, tx, []string{"object"}, risk.query)
		if err != nil {
			c.gap(risk.readFailure(), err)
			if stop = copyInterruption(err); stop != nil {
				break
			}
		} else if total > 0 {
			c.recordRisk(risk, rows, total)
			groups = append(groups, rows)
		}
	}
	c.Rows = sampleSources(groups...)
	if c.Status == Pass {
		c.Reason = "No MULE_INTERNAL databases or line breaks in database or tablespace names."
	} else if c.Total > 0 {
		c.Reason += " Identify the affected objects by OID on the source copy."
	}
	return stop
}

func readCopyStartup(ctx context.Context, tx pgx.Tx, major int, c *Check) error {
	in := input{src: source{major: major}, target: Target{Major: 19, Method: PGUpgrade}}
	names, notes := settingTargets(in)
	names = append(names, lockSetting)
	files, stop := copyStartupFiles(ctx, tx, names, c)
	var active []Row
	if stop == nil && ctx.Err() == nil {
		active, stop = copyStartupOverrides(ctx, tx, major, names, files, c)
	} else {
		c.gap("The scan stopped before effective startup options could be checked.", nil)
	}
	c.Total = len(files) + len(active)
	if c.Total > 0 {
		settingVerdict(c, in.target, notes, files, active)
	} else if c.Status == Pass {
		c.Reason = "No incompatible startup settings or pinned lock capacity found."
	}
	return stop
}

// A NULL value cannot prove a string mode. Keep missing values visible
// even if no parser error accompanies them. Each array has at most one
// entry per allowlisted name, regardless of the number of file entries.
const copyFileSettingsSQL = fileSettings19Fields + `,
 coalesce(pg_catalog.array_agg(DISTINCT name) FILTER (
   WHERE name = ANY($1::text[]) AND setting IS NULL), '{}'::text[])` + fileSettings19From

// Keep the same file filters as U6, including pending changes. Retain
// interruption errors here so a canceled read cannot launch another probe.
func copyStartupFiles(ctx context.Context, tx pgx.Tx, names []string, c *Check) ([]Row, error) {
	var found, unreadable []string
	var malformed bool
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, copyFileSettingsSQL, names).Scan(&found, &malformed, &unreadable)
	})
	if err == nil && (!catalogTextOK(tx, found...) || !catalogTextOK(tx, unreadable...)) {
		err = errCatalogEncoding
	}
	if err != nil || malformed {
		c.gap("Review the server configuration files manually before transferring settings.", err)
	}
	// File evidence is verified only after the savepoint release succeeds.
	if err != nil {
		return nil, copyInterruption(err)
	}
	for _, name := range unreadable {
		c.gap("The configuration file value for "+name+" was unreadable. Check it manually.", nil)
	}
	var rows []Row
	for _, name := range found {
		rows = append(rows, Row{"name": name, "source": "configuration file", "object": "server"})
	}
	return rows, nil
}

// Read only the source, name and a compatibility decision. Keep defaults in
// the bounded input to distinguish missing settings from untouched defaults.
const copyServerSettingsSQL = Tag + `SELECT s.name, s.source,
 CASE WHEN s.setting IS NULL THEN 'unknown'
      WHEN s.name <> 'standard_conforming_strings' THEN 'review'
      WHEN s.setting = 'on' THEN 'compatible'
      WHEN s.setting = 'off' THEN 'review'
      ELSE 'unknown' END, count(*) OVER ()
 FROM pg_catalog.pg_settings s
 WHERE s.name = ANY($2::text[]) ORDER BY s.name LIMIT $1`

func copyStartupOverrides(ctx context.Context, tx pgx.Tx, major int, names []string,
	files []Row, c *Check) ([]Row, error) {
	cols := []string{"name", "source", "compatibility"}
	rows, _, err := readPart(ctx, tx, cols, copyServerSettingsSQL, names)
	if err != nil {
		c.gap("Check the effective startup options on the source copy.", err)
		return nil, copyInterruption(err)
	}
	// settingTargets already limits removals by source version. Only
	// io_workers was introduced during the supported source window.
	for _, name := range names {
		if name == "io_workers" && major < 18 {
			continue
		}
		if !slices.ContainsFunc(rows, func(r Row) bool { return r["name"] == name }) {
			c.gap("The startup setting "+name+" was missing. Check it manually.", nil)
		}
	}
	return copyEffectiveRows(rows, files, c), nil
}

func copyEffectiveRows(rows, files []Row, c *Check) []Row {
	var active []Row
	for _, r := range rows {
		name, source := r["name"], r["source"]
		untouched := source == "default" || source == "dynamic default"
		// Only an untouched promote_trigger_file can legitimately be unset.
		if r["compatibility"] == "unknown" &&
			(!untouched || name != "promote_trigger_file") {
			c.gap("The startup setting "+name+" was unreadable. Check it manually.", nil)
		}
		switch {
		case untouched:
			continue
		case source == "configuration file":
			if slices.ContainsFunc(files, func(f Row) bool { return f["name"] == name }) {
				continue
			}
		case source != "command line":
			c.gap("This session can hide "+name+". Check the server startup options.", nil)
			continue
		}
		// A known override of a removed name, or an explicit lock pin, merits
		// review even when its value is missing. String mode needs a known off.
		if name != stringMode || r["compatibility"] == "review" {
			active = append(active, Row{"name": name, "source": source, "object": "server"})
		}
	}
	return active
}

func readCopyChecksums(ctx context.Context, tx pgx.Tx, c *Check) {
	var mode string
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, checksumsSQL).Scan(&mode)
	})
	if err != nil || !catalogTextOK(tx, mode) || mode != "on" && mode != "off" {
		c.gap("Verify the source data checksums before initializing the target.", err)
		return
	}
	option := "--data-checksums"
	if mode == "off" {
		option = "--no-data-checksums"
	}
	c.Total = 1
	c.Rows = []Row{{"initdb": option}}
	c.Reason = "Use initdb " + option + " for the separate PostgreSQL 19 target " +
		"to match the source before pg_upgrade."
}
