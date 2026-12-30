package upgradecheck

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Only the inputs are projected. PostgreSQL runs the actual filters, counts,
// samples and savepoints. No shared catalog or server setting is changed.
type sharedProjection struct {
	pgx.Tx
	files  []Row
	active []Row
	mode   string
	names  int
}

func (q sharedProjection) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = tx
	return q, nil
}

func (q sharedProjection) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "pg_catalog.pg_file_settings"):
		const files = `(SELECT * FROM pg_catalog.jsonb_to_recordset($2::jsonb)
		AS f(name text, setting text, error text)) AS files`
		sql = strings.Replace(sql, "pg_catalog.pg_file_settings", files, 1)
		args = append(args, q.files)
	case strings.Contains(sql, "data_checksums"):
		return q.Tx.QueryRow(ctx, Tag+"SELECT $1::text", q.mode)
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

func (q sharedProjection) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "pg_catalog.pg_settings"):
		const server = `(SELECT * FROM pg_catalog.jsonb_to_recordset($3::jsonb)
			AS v(name text, setting text, source text))`
		sql = strings.Replace(sql, "pg_catalog.pg_settings", server, 1)
		args = append(args, q.active)
	case strings.Contains(sql, "pg_catalog.pg_database"):
		const db = `(SELECT n::oid AS oid, E'private_db\r' AS datname,
			CASE WHEN n=100 THEN 7 ELSE 6 END AS encoding
			FROM pg_catalog.generate_series(100,99+$2::int) n) AS pg_database`
		sql = strings.Replace(sql, "pg_catalog.pg_database", db, 1)
		// PG19 no longer gives encoding 7 a name. Only on that runner,
		// model the older source name. Use the native lookup for every
		// source version and every other encoding.
		const sourceName = `(CASE WHEN encoding = 7 AND
			pg_catalog.current_setting('server_version_num')::int / 10000 = 19
			THEN 'MULE_INTERNAL' ELSE pg_catalog.pg_encoding_to_char(encoding) END)`
		sql = strings.Replace(sql, "pg_catalog.pg_encoding_to_char(encoding)", sourceName, 1)
		args = append(args, q.names)
	case strings.Contains(sql, "pg_catalog.pg_tablespace"):
		const space = `(SELECT 999::oid AS oid, E'private_space\n' AS spcname
			WHERE $2::int > 0) AS pg_tablespace`
		sql = strings.Replace(sql, "pg_catalog.pg_tablespace", space, 1)
		args = append(args, q.names)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func cleanShared(t *testing.T) sharedProjection {
	t.Helper()
	return sharedProjection{Tx: lockSnapshot(t), files: []Row{}, mode: "on", active: []Row{
		{"name": stringMode, "setting": "on", "source": "default"},
		{"name": testLockName, "setting": "64", "source": "default"},
		{"name": "escape_string_warning", "setting": "on", "source": "default"},
		{"name": "unrelated_private", "setting": "private_value", "source": "session"},
	}}
}

// io_workers is a built-in setting only on the PG18 sources in this rehearsal.
func (q sharedProjection) on18() sharedProjection {
	q.active = slices.Concat(q.active, []Row{
		{"name": "io_workers", "setting": "3", "source": "default"},
	})
	return q
}

// Restore the PG14–16 rows that are absent from the common PG17 projection.
// Only promote_trigger_file has a legitimate unset default among these rows.
func (q sharedProjection) withOlderDefaults(major int) sharedProjection {
	q.active = slices.Clone(q.active)
	if major < 18 {
		q.active = slices.DeleteFunc(q.active, func(r Row) bool { return r["name"] == "io_workers" })
	}
	for _, item := range removedSettings {
		if item.removed <= major || item.removed > 17 {
			continue
		}
		r := Row{"name": item.name, "source": "default"}
		if item.name != "promote_trigger_file" {
			r["setting"] = "private_default"
		}
		q.active = append(q.active, r)
	}
	return q
}

func requireShared(t *testing.T, got []Check) []Check {
	t.Helper()
	ids := []string{"shared_objects", "startup_settings", "checksums"}
	if len(got) != len(ids) {
		t.Fatalf("expected three shared checks, got %d", len(got))
	}
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"private_", "fixture_", `"setting":`, `"value":`, "734219"} {
		if strings.Contains(string(wire), hidden) {
			t.Fatalf("shared report exposed %s", hidden)
		}
	}
	for i, c := range got {
		if c.ID != ids[i] || c.Title == "" || c.Reason == "" || c.Rows == nil ||
			len(c.Rows) != min(c.Total, MaxRows) || c.Incomplete && c.Status == Pass ||
			c.SQLState != "" && !c.Incomplete || c.Status == Unknown && !c.Incomplete {
			t.Fatalf("inconsistent %s: %+v", ids[i], c)
		}
	}
	return got
}

func requireCopyInitdb(t *testing.T, c Check, option string) {
	t.Helper()
	if c.Status != Pass || c.Incomplete || c.Total != 1 ||
		!maps.Equal(c.Rows[0], Row{"initdb": option}) ||
		!strings.Contains(c.Reason, "initdb "+option) || strings.Contains(c.Reason, "pg_checksums") {
		t.Errorf("expected target preparation with %s: %+v", option, c)
	}
}

func TestReadCopySharedCatalog(t *testing.T) {
	tx := lockSnapshot(t)
	src, err := readSource(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	got := requireShared(t, readCopyShared(t.Context(), tx, src.major))
	if src.major < 14 || src.major > 18 {
		requireSharedGaps(t, got)
		return
	}
	for _, c := range got[:2] {
		if c.Status != Pass || c.Total != 0 || c.Incomplete {
			t.Errorf("unexpected risk on the clean source: %+v", c)
		}
	}
	var mode, access string
	if err := tx.QueryRow(t.Context(), Tag+`SELECT current_setting('data_checksums'),
		current_setting('transaction_read_only')`).Scan(&mode, &access); err != nil ||
		access != "on" || mode != "on" && mode != "off" {
		t.Fatalf("expected usable read-only transaction with known checksums: %v", err)
	}
	requireCopyInitdb(t, got[2], map[string]string{"on": "--data-checksums",
		"off": "--no-data-checksums"}[mode])
	// This affects only this read-only transaction and disappears on rollback.
	if _, err := tx.Exec(t.Context(), Tag+"SET LOCAL standard_conforming_strings = on"); err != nil {
		t.Fatal(err)
	}
	next := requireShared(t, readCopyShared(t.Context(), tx, src.major))
	if c := next[1]; c.Status != Unknown || !c.Incomplete || c.Total != 0 ||
		!strings.Contains(c.Reason, stringMode) || !reflect.DeepEqual(got[2], next[2]) {
		t.Errorf("the session may hide a startup option: %+v", c)
	}
}

func TestReadCopySharedObjectTotals(t *testing.T) {
	q := cleanShared(t).on18()
	for _, n := range []int{0, 1, 48, 49, 51} {
		q.names = n
		c := requireShared(t, readCopyShared(t.Context(), q, 18))[0]
		if n == 0 {
			if c.Status != Pass || c.Total != 0 || len(c.Totals) != 0 {
				t.Errorf("empty projection: %+v", c)
			}
			continue
		}
		totals := map[string]int{"encoding": 1, "database": n, "tablespace": 1}
		if c.Status != Block || c.Incomplete || !maps.Equal(c.Totals, totals) || c.Total != n+2 {
			t.Fatalf("lost shared object totals: %+v", c)
		}
		for kind, oid := range map[string]string{
			"encoding": "100", "database": "100", "tablespace": "999",
		} {
			if !slices.ContainsFunc(c.Rows, func(r Row) bool {
				return maps.Equal(r, Row{"kind": kind, "object": oid})
			}) {
				t.Errorf("missing sampled %s OID %s", kind, oid)
			}
		}
		for _, word := range []string{"MULE_INTERNAL", "database", "tablespace", "line break"} {
			if !strings.Contains(c.Reason, word) {
				t.Errorf("expected %q in %q", word, c.Reason)
			}
		}
	}
}

func TestReadCopySharedStartup(t *testing.T) {
	q := cleanShared(t)
	q.active[0]["source"] = "command line"
	q.files = []Row{{"name": stringMode, "setting": " YES "},
		{"name": "unrelated_private", "setting": "private_value"}}
	c := requireShared(t, readCopyShared(t.Context(), q.on18(), 18))[1]
	if c.Status != Pass || c.Total != 0 {
		t.Fatalf("explicit conforming mode is compatible: %+v", c)
	}
	q.active[1] = Row{"name": testLockName, "setting": "734219", "source": "command line"}
	c = requireShared(t, readCopyShared(t.Context(), q.on18(), 18))[1]
	if c.Status != Warn || c.Total != 1 || c.Incomplete ||
		!strings.Contains(c.Reason, "capacity") || strings.Contains(c.Reason, "remove") ||
		strings.Contains(c.Reason, "prevent startup") {
		t.Fatalf("lock capacity alone requires review: %+v", c)
	}
	requireCopySetting(t, c, "command line", "server", testLockName)
	q.files = append(q.files, Row{"name": testLockName, "setting": "64"},
		Row{"name": "IO_WORKERS", "setting": "private_value"},
		Row{"name": "io_workers", "setting": "private_value"},
		Row{"name": "stats_temp_directory", "setting": "/private_path"})
	q.active[0]["setting"] = "off"
	q.active = append(q.active, Row{"name": "io_workers", "setting": "734219",
		"source": "configuration file"})
	for major := 14; major <= 18; major++ {
		src := q.withOlderDefaults(major)
		c = requireShared(t, readCopyShared(t.Context(), src, major))[1]
		want := 4
		if major == 14 {
			want++
			requireCopySetting(t, c, "configuration file", "server", "stats_temp_directory")
		}
		if c.Status != Warn || c.Incomplete || c.Total != want ||
			!strings.Contains(c.Reason, "startup") || !strings.Contains(c.Reason, "capacity") ||
			strings.Contains(c.Reason, "replace "+testLockName) {
			t.Fatalf("PG%d mixed settings: %+v", major, c)
		}
		requireCopySetting(t, c, "configuration file", "server", testLockName)
		requireCopySetting(t, c, "command line", "server", testLockName)
		requireCopySetting(t, c, "configuration file", "server", "io_workers")
		requireCopySetting(t, c, "command line", "server", stringMode)
	}
}

func TestReadCopySharedShadows(t *testing.T) {
	q := cleanShared(t).on18()
	for _, source := range []string{"database", "session", "client"} {
		for _, value := range []string{"on", "off"} {
			q.active[0] = Row{"name": stringMode, "setting": value, "source": source}
			c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
			if c.Status != Unknown || c.Total != 0 || c.SQLState != "" ||
				!strings.Contains(c.Reason, stringMode) || !strings.Contains(c.Reason, "startup") {
				t.Errorf("shadowed setting reported as server evidence: %+v", c)
			}
		}
	}
	q.active[0]["source"] = "configuration file"
	q.active[0]["setting"] = "off"
	c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Warn || c.Incomplete || c.Total != 1 {
		t.Errorf("active file setting still matters after a file edit: %+v", c)
	}
	requireCopySetting(t, c, "configuration file", "server", stringMode)
	q.files = []Row{{"name": "escape_string_warning", "setting": "on", "error": "private_error"}}
	c = requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Warn || !c.Incomplete || c.Total != 2 || !strings.Contains(c.Reason, "file") {
		t.Errorf("malformed file lost its positive evidence or gap: %+v", c)
	}
	requireCopySetting(t, c, "configuration file", "server", "escape_string_warning")
}

func TestReadCopySharedSavepoints(t *testing.T) {
	q := cleanShared(t).on18()
	q.names = 1
	q.files = []Row{{"name": stringMode, "setting": "off"}}
	q.active[1]["source"] = "command line"
	before := requireShared(t, readCopyShared(t.Context(), q, 18))
	for _, tc := range []struct {
		fault       string
		index, kept int
		status      Status
	}{
		{"pg_catalog.pg_tablespace", 0, 2, Block},
		{"pg_catalog.pg_file_settings", 1, 1, Warn},
		{"pg_catalog.pg_settings", 1, 1, Warn},
		{"data_checksums", 2, 0, Unknown},
	} {
		got := requireShared(t, readCopyShared(t.Context(), missingCatalog{q, tc.fault}, 18))
		c := got[tc.index]
		if !c.Incomplete || c.SQLState != "42P01" || c.Status != tc.status || c.Total != tc.kept {
			t.Fatalf("lost earlier evidence or SQLSTATE after %s failed: %+v", tc.fault, c)
		}
		for i := range got {
			if i != tc.index && !reflect.DeepEqual(before[i], got[i]) {
				t.Errorf("%s affected independent %s", tc.fault, got[i].ID)
			}
		}
	}
	after := readCopyShared(t.Context(), q, 18)
	if !reflect.DeepEqual(before, after) {
		t.Error("catalog errors damaged the caller's snapshot")
	}
}

func TestReadCopySharedChecksumModes(t *testing.T) {
	q := cleanShared(t).withOlderDefaults(14)
	for mode, option := range map[string]string{"on": "--data-checksums",
		"off": "--no-data-checksums", "": "", "private_unknown": ""} {
		q.mode = mode
		c := requireShared(t, readCopyShared(t.Context(), q, 14))[2]
		if option != "" {
			requireCopyInitdb(t, c, option)
		} else if c.Status != Unknown || c.Total != 0 || strings.Contains(c.Reason, "--") {
			t.Errorf("unrecognized checksum mode produced initdb instructions: %+v", c)
		}
	}
}

func TestReadCopySharedSeparateSnapshots(t *testing.T) {
	q, other := cleanShared(t).withOlderDefaults(14), cleanShared(t).on18()
	q.names, q.mode = 1, "off"
	results := make(chan []Check, 1)
	ctx := t.Context()
	go func() { results <- readCopyShared(ctx, q, 14) }()
	b := readCopyShared(ctx, other, 18)
	a := requireShared(t, <-results)
	requireShared(t, b)
	if a[0].Status != Block || a[0].Total != 3 || b[0].Status != Pass || b[0].Total != 0 {
		t.Error("independent snapshots mixed their shared evidence")
	}
	requireCopyInitdb(t, a[2], "--no-data-checksums")
	requireCopyInitdb(t, b[2], "--data-checksums")
}

func requireSharedGaps(t *testing.T, got []Check) {
	t.Helper()
	for _, c := range requireShared(t, got) {
		if !c.Incomplete || c.Status != Unknown || c.Total != 0 || strings.Contains(c.Reason, "--") {
			t.Errorf("unread %s looked usable: %+v", c.ID, c)
		}
	}
}

func TestReadCopySharedInvalid(t *testing.T) {
	ctx := t.Context()
	tx := &copyFailedReads{}
	for _, major := range []int{-1, 0, 13, 19, 20} {
		requireSharedGaps(t, readCopyShared(ctx, tx, major))
	}
	requireSharedGaps(t, readCopyShared(nil, tx, 18))
	requireSharedGaps(t, readCopyShared(ctx, nil, 14))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	requireSharedGaps(t, readCopyShared(canceled, tx, 17))
	if len(tx.queries) > 0 {
		t.Errorf("invalid inputs started %d queries", len(tx.queries))
	}
}

func TestReadCopySharedInterrupted(t *testing.T) {
	q := cleanShared(t).on18()
	q.names = 1
	for _, canceled := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		stop := &copyStopTx{Tx: q}
		if canceled {
			stop.cancel = cancel
		}
		got := readCopyShared(ctx, stop, 18)
		cancel()
		c := requireShared(t, got)[0]
		if stop.attempts != 3 || c.Status != Block || !c.Incomplete || c.Total != 2 ||
			!canceled && c.SQLState != "57014" {
			t.Fatalf("interruption lost confirmed risks or read on: %d reads, %+v", stop.attempts, c)
		}
		for _, later := range got[1:] {
			if later.Status != Unknown || !later.Incomplete || later.Total != 0 {
				t.Errorf("unread check passed after interruption: %+v", later)
			}
		}
	}
}

func TestReadCopySharedMissingSettings(t *testing.T) {
	q := cleanShared(t)
	q.active = []Row{}
	c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Unknown || c.Total != 0 || !strings.Contains(c.Reason, "startup") {
		t.Errorf("empty pg_settings did not expose lost evidence: %+v", c)
	}
	q.files = []Row{{"name": testLockName, "setting": "64"}}
	c = requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if c.Status != Warn || !c.Incomplete || c.Total != 1 {
		t.Errorf("file evidence must survive a missing settings inventory: %+v", c)
	}
	requireCopySetting(t, c, "configuration file", "server", testLockName)
}

func TestReadCopySharedMissingIOWorkers(t *testing.T) {
	q := cleanShared(t)
	// PG17 has the common settings and no io_workers. It is complete as is.
	before := requireShared(t, readCopyShared(t.Context(), q, 17))[1]
	if before.Status != Pass || before.Incomplete || before.Total != 0 {
		t.Fatalf("PG17 should have no io_workers requirement: %+v", before)
	}
	missing := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if missing.Status != Unknown || !missing.Incomplete || missing.Total != 0 ||
		!strings.Contains(missing.Reason, "io_workers") {
		t.Errorf("missing PG18 io_workers must be a named gap: %+v", missing)
	}
	after := requireShared(t, readCopyShared(t.Context(), q.on18(), 18))[1]
	if after.Status != Pass || after.Incomplete || after.Total != 0 {
		t.Errorf("PG18 with the default present must clear the gap: %+v", after)
	}
	q.files = []Row{{"name": "escape_string_warning", "setting": "on"}}
	mixed := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
	if mixed.Status != Warn || !mixed.Incomplete || mixed.Total != 1 ||
		!strings.Contains(mixed.Reason, "io_workers") {
		t.Errorf("missing PG18 io_workers lost the independent file risk: %+v", mixed)
	}
	requireCopySetting(t, mixed, "configuration file", "server", "escape_string_warning")
}

// Verify version boundaries against names only. The live caller never needs
// to fetch any of these settings' values to establish their presence.
func TestReadCopySharedVersionNames(t *testing.T) {
	tx := lockSnapshot(t)
	src, err := readSource(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		first, last int
	}{
		{"stats_temp_directory", 14, 14},
		{"force_parallel_mode", 14, 15},
		{"vacuum_defer_cleanup_age", 14, 15},
		{"promote_trigger_file", 14, 15},
		{"old_snapshot_threshold", 14, 16},
		{"db_user_namespace", 14, 16},
		{"io_workers", 18, 18},
		{"escape_string_warning", 14, 18},
	} {
		const exists = Tag + `SELECT EXISTS(SELECT FROM pg_catalog.pg_settings WHERE name=$1)`
		var present bool
		if err := tx.QueryRow(t.Context(), exists, tc.name).Scan(&present); err != nil {
			t.Fatalf("PG%d could not verify %s: %v", src.major, tc.name, err)
		}
		if present != (tc.first <= src.major && src.major <= tc.last) {
			t.Errorf("PG%d %s presence %t, expected PG%d through %d",
				src.major, tc.name, present, tc.first, tc.last)
		}
	}
}

// A present name alone cannot establish a required startup setting if the
// value or its origin is missing. Leave unrelated optional defaults alone.
func TestReadCopySharedNullSettings(t *testing.T) {
	q := cleanShared(t).on18()
	for i, row := range q.active {
		name := row["name"]
		if name == "unrelated_private" {
			continue
		}
		for _, field := range []string{"setting", "source"} {
			q.active[i] = maps.Clone(row)
			delete(q.active[i], field)
			c := requireShared(t, readCopyShared(t.Context(), q, 18))[1]
			if c.Status != Unknown || !c.Incomplete || c.Total != 0 ||
				!strings.Contains(c.Reason, name) {
				t.Errorf("%s with null %s needs a named gap: %+v", name, field, c)
			}
		}
		q.active[i] = row
	}
	q = q.withOlderDefaults(14)
	c := requireShared(t, readCopyShared(t.Context(), q, 14))[1]
	if c.Status != Pass || c.Incomplete || c.Total != 0 {
		t.Errorf("an unset optional PG14 default is compatible: %+v", c)
	}
}
