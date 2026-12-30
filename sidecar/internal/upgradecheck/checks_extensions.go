package upgradecheck

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Bound the comparison while retaining the true count and policy evidence.
const maxExtensions = 1000

// U2: installed extensions against the target's available versions.
// plpgsql ships with every major, so it is not compared.
var installedSQL = Tag + `SELECT e.extname::text, e.extversion::text, count(*) OVER ()
FROM pg_catalog.pg_extension e
WHERE e.extname <> 'plpgsql'
ORDER BY (e.extname = 'hypopg') DESC, e.extname
LIMIT $1`

var targetMajorSQL = Tag + `SELECT current_setting('server_version_num')::int`

type extension struct{ name, version string }

// U2 owns the observation. A populated inventory, including an empty one,
// can be reused without acquiring another source or target snapshot.
func (f *briefFacts) compareOnTarget(ctx context.Context, q pgx.Tx, in input) error {
	if f.installed == nil && f.available == nil && f.installedErr == nil && f.availableWhy == "" {
		f.installedErr = f.readExtensions(ctx, q, in)
	}
	return f.installedErr
}

func (f *briefFacts) readExtensions(ctx context.Context, q pgx.Tx, in input) error {
	f.installed, f.installedTotal, f.installedErr = readInstalled(ctx, q)
	selected := in.opts.TargetDB != nil || in.opts.TargetDatabase != ""
	if f.installedErr != nil || (!selected && len(f.installed) == 0) {
		return f.installedErr
	}
	in.opts.brief = f
	f.available, f.availableWhy = targetVersions(ctx, in, f.comparedExtensions())
	if f.available != nil && in.target.Major > in.src.major {
		f.comparison = memberScope(in)
	}
	if in.target.Normalized().Method != PGUpgrade {
		f.typeErr = f.readRequiredTypes(ctx, q)
		f.schemaErr = f.readSchemas(ctx, q)
	}
	return nil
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
		if f.availableWhy != "" {
			return Check{Status: Unknown, Rows: []Row{}, Reason: f.availableWhy}, nil
		}
		return Check{Status: Pass, Rows: []Row{},
			Reason: "no extensions beyond plpgsql are installed"}, nil
	}
	c := f.assessExtensions(in.src.major, in.target)
	if f.inventoryTotal() > len(f.comparedExtensions()) {
		if c.Status == Pass {
			c.Reason = ""
		}
		c.gap(f.inventoryLimit(), nil)
		// Without peer evidence every extension in the source count is unchecked.
		// Otherwise only observed problems contribute to the affected count.
		if f.available == nil {
			c.Total = max(c.Total, f.installedTotal)
		}
	}
	return c, nil
}

func (f *briefFacts) comparedExtensions() []extension {
	return f.installed[:min(len(f.installed), maxExtensions)]
}

func readInstalled(ctx context.Context, q pgx.Tx) ([]extension, int, error) {
	rows, err := q.Query(ctx, installedSQL, maxExtensions+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []extension{}
	var total int
	for rows.Next() {
		var e extension
		if err := rows.Scan(&e.name, &e.version, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out[:min(len(out), maxExtensions)], total, nil
}

// Version-only comparisons treat an observed empty inventory as no offers.
func compareExtensions(installed []extension, available map[string][]string) Check {
	if available == nil {
		available = map[string][]string{}
	}
	f := briefFacts{installed: installed, available: available}
	out := f.assessExtensions(0, Target{})
	// An offered version alone does not establish a safe update path.
	if out.Status == Warn {
		out.Incomplete = true
	}
	return out
}

func unverifiedExtensions(installed []extension, why string) Check {
	f := briefFacts{installed: installed, availableWhy: why}
	return f.assessExtensions(0, Target{})
}

func (f *briefFacts) assessExtensions(src int, t Target) Check {
	out := Check{Status: Pass, Rows: []Row{}}
	var issues extensionIssue
	var problems []extensionChoice
	var refused []string
	for _, item := range f.choices(src, t) {
		if item.issues&restricted != 0 {
			refused = append(refused, item.Extension)
		}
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
	if len(refused) > 0 {
		out.Reason = "Azure refuses " + named(refused) + ". " + out.Reason
	}
	if f.comparison != "" {
		out.scopeComparison(f.comparison, problems)
	}
	if issues&activeMismatch != 0 {
		out.gap(activeGap, nil)
	}
	if f.available == nil {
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

// The member can show a script path or a receiver requirement. Matching
// versions alone cannot certify the deployment, and a missing package on
// the member cannot establish a refusal on the planned deployment.
func (out *Check) scopeComparison(scope string, problems []extensionChoice) {
	const confirmed = foundPath | noUpdatePath | noDefault | noInstallation |
		needsType | differentSchema
	incomplete := len(problems) == 0
	blocked := false
	for _, item := range problems {
		blocked = blocked || item.Blocker
		if item.issues&confirmed == 0 || item.issues&(unchecked|unavailable|missingFiles) != 0 {
			incomplete = true
		}
	}
	if out.Status == Block && !blocked {
		out.Status = Warn
	}
	if incomplete {
		out.gap(scope, nil)
	} else {
		out.Reason += " " + scope
	}
}

const activeGap = "Reconcile active extension versions on the subscriber."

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
	return Warn, "Verify a supported update path before considering ALTER EXTENSION. " +
		"Rehearse on a copy."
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
	if c.ActiveVersion != "" {
		r["active_version"] = c.ActiveVersion
	}
	if c.issues&restricted != 0 {
		r["provider"] = "Azure blocks this in-place upgrade"
		r["policy"] = azureReason
		if c.TargetVersions == nil {
			r["target"] = "not checked"
		}
	}
	if c.detail != "" {
		r["plan"] = c.detail
	}
	return r
}
