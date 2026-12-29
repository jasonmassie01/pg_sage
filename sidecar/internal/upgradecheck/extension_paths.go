package upgradecheck

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

type extensionOffer struct {
	preferred, receiver, command string
	pair, linked                 bool
}

var availableSQL = Tag + `SELECT v.name::text, array_agg(v.version::text ORDER BY v.version),
       coalesce(a.default_version, ''), coalesce(a.installed_version, ''),
       pg_catalog.format('ALTER EXTENSION %I UPDATE', v.name)
FROM pg_catalog.pg_available_extension_versions v
LEFT JOIN pg_catalog.pg_available_extensions a ON a.name = v.name
WHERE v.name = ANY($1)
GROUP BY v.name, a.default_version, a.installed_version`

var pathSQL = Tag + `SELECT x.name, p.source IS NOT NULL, p.path IS NOT NULL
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
		if err := rows.Scan(&name, &list, &o.preferred, &o.receiver, &o.command); err != nil {
			return nil, nil, err
		}
		versions[name], offers[name] = list, o
	}
	return versions, offers, rows.Err()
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
		var pair, linked bool
		if err := rows.Scan(&name, &pair, &linked); err != nil {
			return err
		}
		o, ok := offers[name]
		if !ok || seen[name] {
			return errors.New("inconsistent extension path inventory")
		}
		seen[name] = true
		o.pair, o.linked = pair, linked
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
