package upgradecheck

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// maxExtensions bounds the installed extensions compared; a database has
// far fewer.
const maxExtensions = 1000

// U2: installed extensions against the target's available versions.
// plpgsql ships with every major, so it is not compared.
var installedSQL = Tag + `SELECT e.extname::text, e.extversion::text
FROM pg_catalog.pg_extension e
WHERE e.extname <> 'plpgsql'
ORDER BY 1
LIMIT $1`

var targetMajorSQL = Tag + `SELECT current_setting('server_version_num')::int`

var availableSQL = Tag + `SELECT v.name::text, array_agg(v.version::text ORDER BY v.version)
FROM pg_catalog.pg_available_extension_versions v
WHERE v.name = ANY($1)
GROUP BY v.name`

type extension struct{ name, version string }

func (f *briefFacts) compareOnTarget(ctx context.Context, q pgx.Tx, in input) error {
	f.installed, f.installedErr = readInstalled(ctx, q)
	if f.installedErr == nil && len(f.installed) > 0 {
		f.available, f.availableWhy = targetVersions(ctx, in, f.installed)
	}
	return f.installedErr
}

func checkExtensions(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	f := in.opts.brief
	if f == nil {
		f = &briefFacts{}
	}
	if err := f.compareOnTarget(ctx, q, in); err != nil {
		return Check{}, err
	}
	if len(f.installed) == 0 {
		return Check{Status: Pass, Rows: []Row{},
			Reason: "no extensions beyond plpgsql are installed"}, nil
	}
	installed := f.installed
	var refused extension
	for i, e := range installed {
		if azureRefuses(in.target, e.name) {
			refused = e
			installed = slices.Delete(slices.Clone(installed), i, i+1)
			break
		}
	}
	var c Check
	if f.available == nil {
		c = unverifiedExtensions(installed, f.availableWhy)
	} else {
		c = compareExtensions(installed, f.available)
	}
	if refused.name != "" {
		c = withProviderRefusal(c, refused, f.available)
	}
	return c, nil
}

func azureRefuses(t Target, name string) bool {
	return name == "hypopg" && t.Provider == providerAzure && t.Method == PGUpgrade
}

const azureRefusal = "Azure's in-place upgrade precheck refuses hypopg. Verify " +
	"dependencies and rehearse removal and restoration before scheduling the upgrade."

// Provider refusal is independent of the member's extension catalog. Keep
// this row ahead of the sample cap and count the installed extension once.
func withProviderRefusal(c Check, e extension, available map[string][]string) Check {
	row := Row{"extension": e.name, "installed_version": e.version, "policy": azureRefusal}
	switch {
	case available == nil:
		c.Incomplete = true
		row["target"] = "not checked"
	case len(available[e.name]) == 0:
		row["target"] = "not available"
	default:
		row["target"] = "offers " + strings.Join(available[e.name], ", ")
	}
	if c.Status == Pass {
		c.Reason = azureRefusal
	} else {
		c.Reason = azureRefusal + " " + c.Reason
	}
	c.Status, c.Total = Block, c.Total+1
	c.Rows = append([]Row{row}, c.Rows[:min(len(c.Rows), MaxRows-1)]...)
	return c
}

func readInstalled(ctx context.Context, q pgx.Tx) ([]extension, error) {
	rows, err := q.Query(ctx, installedSQL, maxExtensions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []extension
	for rows.Next() {
		var e extension
		if err := rows.Scan(&e.name, &e.version); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// readAvailable reads the target member's major and the versions it
// offers of each installed extension, in its own read-only snapshot.
func readAvailable(ctx context.Context, db *pgxpool.Pool, timeout time.Duration,
	installed []extension) (map[string][]string, int, error) {
	tx, err := catalogread.BeginSnapshot(ctx, db, Tag, timeout)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // read-only
	var versionNum int
	if err := tx.QueryRow(ctx, targetMajorSQL).Scan(&versionNum); err != nil {
		return nil, 0, err
	}
	names := make([]string, len(installed))
	for i, e := range installed {
		names[i] = e.name
	}
	rows, err := tx.Query(ctx, availableSQL, names)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var name string
		var versions []string
		if err := rows.Scan(&name, &versions); err != nil {
			return nil, 0, err
		}
		out[name] = versions
	}
	return out, versionNum / 10000, rows.Err()
}

// unverifiedExtensions lists what is installed when the target side is
// not known: unknown, never pass.
func unverifiedExtensions(installed []extension, why string) Check {
	out := Check{Status: Unknown, Total: len(installed), Rows: []Row{},
		Reason: "installed extensions not checked against the target: " + why}
	for _, e := range installed {
		if len(out.Rows) == MaxRows {
			break
		}
		out.Rows = append(out.Rows, Row{"extension": e.name, "installed_version": e.version})
	}
	return out
}

// compareExtensions blocks on an extension the target does not offer and
// distinguishes a version mismatch from proof of an update path.
func compareExtensions(installed []extension, available map[string][]string) Check {
	out := Check{Status: Pass, Rows: []Row{},
		Reason: "the target offers every installed extension at its installed version"}
	for _, e := range installed {
		versions := available[e.name]
		var row Row
		switch {
		case len(versions) == 0:
			out.Status = worst(out.Status, Block)
			row = Row{"extension": e.name, "installed_version": e.version,
				"target": "not available"}
		case !slices.Contains(versions, e.version):
			out.Status = worst(out.Status, Warn)
			out.Incomplete = true
			row = Row{"extension": e.name, "installed_version": e.version,
				"target": "offers " + strings.Join(versions, ", ")}
		default:
			continue
		}
		out.Total++
		if len(out.Rows) < MaxRows {
			out.Rows = append(out.Rows, row)
		}
	}
	if out.Status == Block {
		out.Reason = "The target lacks installed extensions. Confirm compatibility and " +
			"arrange installation before upgrading."
	}
	if out.Incomplete {
		guidance := "Verify a supported update path before considering ALTER EXTENSION. " +
			"Available versions alone cannot establish the sequence or timing."
		if out.Status == Block {
			out.Reason += " " + guidance
		} else {
			out.Reason = guidance
		}
	}
	return out
}
