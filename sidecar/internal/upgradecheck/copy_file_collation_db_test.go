package upgradecheck

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Run only projected files. PostgreSQL supplies the two real collations,
// and the same query sees each input independently of the database locale.
type collatedFileRows struct {
	pgx.Tx
	t       *testing.T
	turkish bool
	rows    []Row
}

func (q collatedFileRows) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = sp
	return q, nil
}

func (q collatedFileRows) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	const relation = "pg_catalog.pg_file_settings"
	const input = ` AS name, setting, error FROM pg_catalog.jsonb_to_recordset($2::jsonb)
		AS r(name text, setting text, error text)) AS projected`
	const ascii = `(SELECT name COLLATE pg_catalog."C"` + input
	const turkish = `(SELECT name COLLATE pg_catalog."tr-TR-x-icu"` + input
	if (sql != fileSettings19SQL && sql != copyFileSettingsSQL) ||
		strings.Count(sql, relation) != 1 || len(args) != 1 {
		q.t.Fatal("expected one projected file source and a bound list of names")
	}
	files := ascii
	if q.turkish {
		files = turkish
	}
	sql = strings.Replace(sql, relation, files, 1)
	return q.Tx.QueryRow(ctx, sql, append(args, q.rows)...)
}

// Verify the actual ICU provider and case mapping before checking either reader.
// Parallel snapshots, cancellation and malformed input are in the shared suite.
func TestReadCopySharedFileCollation(t *testing.T) {
	src := cleanShared(t).on18()
	const control = Tag + `SELECT pg_catalog.lower('I'::text COLLATE pg_catalog."C"),
		pg_catalog.lower('I'::text COLLATE pg_catalog."tr-TR-x-icu"), c.collprovider::text
		FROM pg_catalog.pg_collation c
		WHERE c.oid = 'pg_catalog."tr-TR-x-icu"'::pg_catalog.regcollation`
	var ascii, turkish, provider string
	err := src.Tx.QueryRow(t.Context(), control).Scan(&ascii, &turkish, &provider)
	if err != nil || ascii != "i" || turkish != "\u0131" || provider != "i" {
		t.Fatalf("expected distinct C and Turkish ICU mappings, got %q %q %q (%v)",
			ascii, turkish, provider, err)
	}
	for _, locale := range []string{"C", "tr-TR-x-icu"} {
		t.Run(locale, func(t *testing.T) {
			q := collatedFileRows{Tx: src, t: t, turkish: locale != "C"}
			checkFileNameCollation(t, q)
		})
	}
}

func checkFileNameCollation(t *testing.T, q collatedFileRows) {
	t.Helper()
	for _, name := range []string{"io_workers", testLockName, "escape_string_warning", stringMode} {
		upper := strings.ToUpper(name)
		value := map[string]string{"io_workers": "3", testLockName: "64",
			"escape_string_warning": "on", stringMode: "OFF"}[name]
		q.rows = []Row{{"name": upper, "setting": value}}
		expectCollatedFile(t, q, name, Warn, false)
		q.rows = append(q.rows, Row{"name": name, "setting": value})
		expectCollatedFile(t, q, name, Warn, false)
		q.rows = []Row{{"name": upper}}
		if name == stringMode {
			expectCollatedFile(t, q, name, Unknown, true)
		} else {
			expectCollatedFile(t, q, name, Warn, true)
		}
	}
	q.rows = []Row{{"name": "STANDARD_CONFORMING_STRINGS", "setting": " ON "}}
	expectCollatedFile(t, q, stringMode, Pass, false)
	q.rows = []Row{}
	expectCollatedFile(t, q, "", Pass, false)
}

func expectCollatedFile(t *testing.T, q collatedFileRows, name string, want Status, gap bool) {
	t.Helper()
	base := stateInput19()
	names, _ := settingTargets(base)
	n := 0
	if want == Warn {
		n = 1
	}
	prior := Check{Status: Pass}
	rows := readFiles19(t.Context(), q, append(names, lockSetting), &prior)
	if prior.SQLState != "" || len(rows) != n || (!gap && prior.Incomplete) {
		t.Errorf("U6 projection for %q expected %d results, got %d, %v", name, n, len(rows), prior)
	}
	if n == 1 && len(rows) == 1 && !maps.Equal(rows[0], Row{"name": name, "setting": "",
		"source": "configuration file", "object": "server"}) {
		t.Errorf("U6 lost canonical file name or returned a value for %s", name)
	}
	c := Check{Status: Pass}
	err := readCopyStartup(t.Context(), q, 18, &c)
	if err != nil || c.Status != want || c.Incomplete != gap || c.SQLState != "" ||
		c.Total != n || len(c.Rows) != n || gap && !strings.Contains(c.Reason, name) {
		t.Errorf("copy file evidence for %q expected %s, gap=%t: %+v (%v)", name, want, gap, c, err)
	}
	if n == 1 {
		requireCopySetting(t, c, "configuration file", "server", name)
	}
}
