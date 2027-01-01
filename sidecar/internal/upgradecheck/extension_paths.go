package upgradecheck

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

type extensionOffer struct {
	preferred, receiver, path string
	sourceSchema, peerSchema  string
	pair, linked, required    bool
	noControl                 bool
}

// A control can exist with only update scripts, or no default. A database
// can also have an installed extension with no current package files.
var availableSQL = Tag + `SELECT x.name,
       coalesce(array_agg(v.version::text ORDER BY v.version)
         FILTER (WHERE v.version IS NOT NULL), ARRAY[]::text[]),
       coalesce(a.default_version, ''), coalesce(e.extversion, ''), a.name IS NULL,
       coalesce(n.nspname::text, '')
FROM pg_catalog.unnest($1::text[]) AS x(name)
LEFT JOIN pg_catalog.pg_available_extensions a ON a.name::text = x.name
LEFT JOIN pg_catalog.pg_extension e ON e.extname::text = x.name
LEFT JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
LEFT JOIN pg_catalog.pg_available_extension_versions v ON v.name = a.name
WHERE a.name IS NOT NULL OR e.extname IS NOT NULL
GROUP BY x.name, a.name, a.default_version, e.extversion, n.nspname`

var pathSQL = Tag + `SELECT x.name, p.source IS NOT NULL, coalesce(p.path, '')
FROM ROWS FROM (pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[]),
                pg_catalog.unnest($3::text[])) AS x(name, installed, preferred)
LEFT JOIN LATERAL pg_catalog.pg_extension_update_paths(x.name) p
  ON p.source = x.installed AND p.target = x.preferred`

// Read the target once. Package files can still change before the rehearsal.
func readAvailable(ctx context.Context, in input, installed []extension) (
	map[string][]string, int, error) {
	tx, err := catalogread.BeginSnapshot(ctx, in.opts.TargetDB, Tag, in.opts.timeout())
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // read-only
	var versionNum int
	if err := tx.QueryRow(ctx, targetMajorSQL).Scan(&versionNum); err != nil {
		return nil, 0, err
	}
	major := versionNum / 10000
	if major != in.target.Major {
		return nil, major, nil
	}
	// Even an empty inventory needs the selected member's major, but no package scan.
	if len(installed) == 0 {
		return map[string][]string{}, major, nil
	}
	versions, offers, err := readOffers(ctx, tx, installed)
	if err != nil {
		return nil, major, err
	}
	if f := in.opts.brief; f != nil {
		f.offers = offers
		if in.target.Normalized().Method == PGUpgrade {
			f.pathErr = readUpdatePaths(ctx, tx, installed, offers)
		}
	}
	return versions, major, nil
}

func readOffers(ctx context.Context, tx pgx.Tx, installed []extension) (
	map[string][]string, map[string]extensionOffer, error) {
	names := make([]string, len(installed))
	for i, e := range installed {
		names[i] = e.name
	}
	rows, err := tx.Query(ctx, availableSQL, names)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	versions := map[string][]string{}
	offers := map[string]extensionOffer{}
	for rows.Next() {
		var name string
		var list []string
		var o extensionOffer
		if err := rows.Scan(&name, &list, &o.preferred, &o.receiver, &o.noControl,
			&o.peerSchema); err != nil {
			return nil, nil, err
		}
		versions[name], offers[name] = list, o
	}
	return versions, offers, rows.Err()
}

// Only compare locations of already installed receivers. extnamespace is
// the package's advertised schema, not proof of any individual type's location.
var schemaSQL = Tag + `SELECT e.extname::text, n.nspname::text
FROM pg_catalog.pg_extension e
JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
WHERE e.extname::text = ANY($1::text[])`

func (f *briefFacts) readSchemas(ctx context.Context, tx pgx.Tx) error {
	var names []string
	for _, e := range f.comparedExtensions() {
		if f.offers[e.name].receiver != "" {
			names = append(names, e.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	locations := make(map[string]string, len(names))
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, schemaSQL, names)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name, schema string
			if err := rows.Scan(&name, &schema); err != nil {
				return err
			}
			locations[name] = schema
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, name := range names {
		o := f.offers[name]
		if locations[name] == "" || o.peerSchema == "" {
			err = errors.New("missing extension schema")
			continue
		}
		o.sourceSchema = locations[name]
		f.offers[name] = o
	}
	return err
}

// A missing pair and a NULL path both preclude this particular update.
// A non-NULL path only says that PostgreSQL found the scripts.
func readUpdatePaths(ctx context.Context, tx pgx.Tx, installed []extension,
	offers map[string]extensionOffer) error {
	var names, from, to []string
	for _, e := range installed {
		dest := offers[e.name].preferred
		if dest != "" && dest != e.version {
			names = append(names, e.name)
			from = append(from, e.version)
			to = append(to, dest)
		}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, pathSQL, names, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make(map[string]bool, len(names))
	for rows.Next() {
		var name string
		var pair bool
		var path string
		if err := rows.Scan(&name, &pair, &path); err != nil {
			return err
		}
		o, ok := offers[name]
		if !ok || seen[name] {
			return errors.New("inconsistent extension path inventory")
		}
		seen[name] = true
		o.pair, o.linked, o.path = pair, path != "", path
		offers[name] = o
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(seen) != len(names) {
		return errors.New("incomplete extension path inventory")
	}
	return nil
}

// Trace column types through domains, arrays, composite fields and ranges.
// UNION visits each extension/type pair once even when paths converge.
// Build catalog edges once. A deep column path can otherwise repeat the
// same attribute join for each step through a composite or array.
var requiredTypesSQL = Tag + `WITH RECURSIVE type_edges(child, parent) AS MATERIALIZED (
    SELECT typbasetype, oid FROM pg_catalog.pg_type WHERE typbasetype <> 0
    UNION ALL
    SELECT typelem, oid FROM pg_catalog.pg_type WHERE typelem <> 0
    UNION ALL
    SELECT a.atttypid, c.reltype
    FROM pg_catalog.pg_class c JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
    WHERE c.reltype <> 0 AND a.attnum > 0 AND NOT a.attisdropped
    UNION ALL
    SELECT rngsubtype, rngtypid FROM pg_catalog.pg_range
    UNION ALL
    SELECT rngtypid, rngmultitypid FROM pg_catalog.pg_range
), supplied(name, id) AS (
    -- A relation may own its row type without direct type membership.
    SELECT e.extname, coalesce(r.reltype, m.objid)
    FROM pg_catalog.pg_extension e
    JOIN pg_catalog.pg_depend m ON m.refobjid = e.oid
    LEFT JOIN pg_catalog.pg_class r
      ON m.classid = 'pg_catalog.pg_class'::regclass AND r.oid = m.objid
    WHERE m.refclassid = 'pg_catalog.pg_extension'::regclass
      AND m.deptype = 'e' AND m.objsubid = 0
      AND (m.classid = 'pg_catalog.pg_type'::regclass OR r.reltype <> 0)
      AND e.extname::text = ANY($1::text[])
    UNION
    SELECT s.name, c.parent
    FROM supplied s JOIN type_edges c ON c.child = s.id
)
SELECT DISTINCT s.name::text
FROM supplied s JOIN pg_catalog.pg_attribute a ON a.atttypid = s.id
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
WHERE a.attnum > 0 AND NOT a.attisdropped
  AND c.relkind IN ('r','p','m','f') AND c.relpersistence <> 't'
  AND NOT EXISTS (
    SELECT 1 FROM pg_catalog.pg_depend own
    WHERE own.classid = 'pg_catalog.pg_class'::regclass AND own.objid = c.oid
      AND own.refclassid = 'pg_catalog.pg_extension'::regclass AND own.deptype = 'e'
  )`

func (f *briefFacts) readRequiredTypes(ctx context.Context, tx pgx.Tx) error {
	var names []string
	for _, e := range f.comparedExtensions() {
		if o, ok := f.offers[e.name]; ok && o.receiver == "" {
			names = append(names, e.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	var used []string
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, requiredTypesSQL, names)
		if err != nil {
			return err
		}
		used, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return err
	}
	for _, name := range used {
		o := f.offers[name]
		o.required = true
		f.offers[name] = o
	}
	return nil
}
