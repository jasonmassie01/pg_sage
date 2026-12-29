package upgradecheck

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Compare a bounded prefix. One extra row distinguishes a full inventory
// from a partial one without sending every name to the peer.
const maxExtensions = 1000

// U2: installed extensions against the target's available versions.
// plpgsql ships with every major, so it is not compared.
var installedSQL = Tag + `SELECT e.extname::text, e.extversion::text
FROM pg_catalog.pg_extension e
WHERE e.extname <> 'plpgsql'
ORDER BY 1
LIMIT $1`

var targetMajorSQL = Tag + `SELECT current_setting('server_version_num')::int`

type extension struct{ name, version string }

func (f *briefFacts) readExtensions(ctx context.Context, q pgx.Tx, in input) error {
	installed, err := readInstalled(ctx, q)
	if err != nil {
		return err
	}
	f.installed = installed
	if len(installed) > 0 {
		in.opts.brief = f
		f.available, f.availableWhy = targetVersions(ctx, in, f.comparedExtensions())
		if in.target.Normalized().Method != PGUpgrade {
			f.typeErr = f.readRequiredTypes(ctx, q)
			f.schemaErr = f.readSchemas(ctx, q)
		}
	}
	return nil
}

func checkExtensions(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	f := in.opts.brief
	if f == nil {
		f = &briefFacts{}
		f.installedErr = f.readExtensions(ctx, q, in)
	}
	if f.installedErr != nil {
		return Check{}, f.installedErr
	}
	if len(f.installed) == 0 {
		return Check{Status: Pass, Rows: []Row{},
			Reason: "no extensions beyond plpgsql are installed"}, nil
	}
	installed := f.comparedExtensions()
	var c Check
	switch {
	case in.target.Provider == providerAzure || len(f.offers) > 0:
		c = f.assessExtensions(in.src.major, in.target)
	case f.available == nil:
		c = unverifiedExtensions(installed, f.availableWhy)
	default:
		c = compareExtensions(installed, f.available)
	}
	if len(f.installed) > maxExtensions {
		if c.Status == Pass {
			c.Reason = ""
		}
		c.gap(inventoryLimit(), nil)
	}
	return c, nil
}

func (f *briefFacts) comparedExtensions() []extension {
	return f.installed[:min(len(f.installed), maxExtensions)]
}

func inventoryLimit() string {
	return "The inventory stops at the first " + strconv.Itoa(maxExtensions) +
		" extensions. Review the remaining extensions before upgrading."
}

func readInstalled(ctx context.Context, q pgx.Tx) ([]extension, error) {
	rows, err := q.Query(ctx, installedSQL, maxExtensions+1)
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

// Version-only comparisons treat an observed empty inventory as no offers.
func compareExtensions(installed []extension, available map[string][]string) Check {
	if available == nil {
		available = map[string][]string{}
	}
	f := briefFacts{installed: installed, available: available}
	return f.assessExtensions(0, Target{})
}

func unverifiedExtensions(installed []extension, why string) Check {
	f := briefFacts{installed: installed, availableWhy: why}
	return f.assessExtensions(0, Target{})
}

func (f *briefFacts) assessExtensions(src int, t Target) Check {
	out := Check{Status: Pass, Rows: []Row{}}
	var issues extensionIssue
	var problems []extensionChoice
	for _, item := range f.choices(src, t) {
		if item.issues != 0 {
			issues |= item.issues
			problems = append(problems, item)
		}
	}
	out.Total = len(problems)
	for _, item := range examples(problems, MaxRows)[:min(out.Total, MaxRows)] {
		out.Rows = append(out.Rows, item.row())
	}
	out.Status, out.Reason = issues.verdict(t.Normalized().Method)
	switch {
	case f.available == nil:
		why := "installed extensions not checked against the target: " + f.availableWhy
		if out.Status == Block {
			out.gap(why, nil)
		} else {
			out.Status, out.Reason = Unknown, why
		}
	}
	if why, err := f.comparisonGap(); err != nil {
		if out.Status == Pass {
			out.Reason = ""
		}
		out.gap(why, err)
	}
	return out
}

const pathGap = "Could not check the target update scripts. Retry before upgrading."

const typeGap = "Could not check source column types. Verify the receiver before copying."

const schemaGap = "Could not compare extension schemas. Check both databases before copying."

func (f *briefFacts) comparisonGap() (string, error) {
	switch {
	case f.pathErr != nil:
		return pathGap, f.pathErr
	case f.typeErr != nil && f.schemaErr != nil:
		return typeGap + " " + schemaGap, errors.Join(f.typeErr, f.schemaErr)
	case f.typeErr != nil:
		return typeGap, f.typeErr
	case f.schemaErr != nil:
		return schemaGap, f.schemaErr
	default:
		return "", nil
	}
}

func (i extensionIssue) verdict(method string) (Status, string) {
	var reasons []string
	if i&restricted != 0 {
		reasons = append(reasons, azureReason)
	}
	if i&unavailable != 0 {
		reasons = append(reasons, "The target does not offer some installed extensions. "+
			"Verify package availability before upgrading.")
	}
	if i&noInstallation != 0 {
		reasons = append(reasons, "The receiver needs a package it can install before copying.")
	}
	if len(reasons) > 0 {
		return Block, strings.Join(reasons, " ")
	}
	switch {
	case i == 0:
		return Pass, "the checked extension versions match"
	case i&missingFiles != 0:
		return Warn, "Verify missing package files and schema compatibility before copying."
	case i&differentSchema != 0:
		return Warn, "Extension schemas differ. " +
			"Verify qualified names and version compatibility before copying."
	case method != PGUpgrade:
		return Warn, "Check the receiver's schema and prepare compatible versions before copying."
	case i&noDefault != 0:
		reasons = append(reasons, "Some packages have no default. Check explicit versions.")
	}
	if i&noUpdatePath != 0 {
		reasons = append(reasons, "Some defaults lack an update path. Check retained versions.")
	}
	if i&unchecked != 0 {
		reasons = append(reasons, "The default version differs from the installed version.")
	}
	if len(reasons) != 0 {
		return Warn, strings.Join(reasons, " ") + " Check direction and rehearse on a copy."
	}
	if i&foundPath != 0 {
		return Warn, "Scripts can move backwards. Check direction and rehearse on a copy."
	}
	return Warn, "Verify the path before considering ALTER EXTENSION and rehearse on a copy."
}

const azureReason = "Azure lists an in-place upgrade restriction. Run Upgrade Validation " +
	"Checks and review dependencies, retained state and recovery on a copy."

func (c extensionChoice) row() Row {
	r := Row{"extension": c.Extension, "installed_version": c.InstalledVersion}
	switch {
	case c.issues&noInstallation != 0:
		r["target"] = "no fresh installation available"
	case c.issues&unavailable != 0:
		r["target"] = "not available"
	case len(c.TargetVersions) > 0:
		r["target"] = "offers " + strings.Join(c.TargetVersions, ", ")
	}
	if c.issues&restricted != 0 {
		r["provider"] = "Azure blocks this in-place upgrade"
	}
	if c.detail != "" {
		r["plan"] = c.detail
	}
	return r
}
