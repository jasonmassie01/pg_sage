package upgradecheck

import (
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// One name can have several independent problems. Keep each kind visible
// in the short checklist and in U2 without counting a package twice.
type extensionIssue uint16

const (
	restricted extensionIssue = 1 << iota
	unavailable
	changedVersion
	noUpdatePath
	unchecked
	foundPath
	noDefault
	needsType
	noInstallation
	missingFiles
	differentSchema
	activeMismatch
	prepareReceiver // checklist only
)

type extensionChoice struct {
	ExtensionStep
	issues  extensionIssue
	detail  string
	prepare bool
}

// Microsoft Learn, Major version upgrades in Azure Database for PostgreSQL,
// 2026-12-24. Only name-based rules apply here. The operator must repeat
// the provider's validation for the actual path before scheduling the move.
func azureRestriction(src int, t Target, name string) bool {
	if t.Provider != providerAzure || t.Normalized().Method != PGUpgrade {
		return false
	}
	dst := t.Major
	switch name {
	case "session_variable", "anon", "age", "pg_repack", "hypopg", "pg_partman":
		return true
	case "semver":
		return dst == 16 || dst == 17
	case "azure_local_ai":
		return dst == 17 || dst == 18
	case "azure_ai", "pg_diskann":
		return dst == 18
	case "pgrouting":
		return dst == 15 || dst == 18 || (src < 16 && dst >= 16)
	case "timescaledb":
		// Azure explicitly rules out paths outside the listed pairs.
		return dst > 18 || (src == 14 && dst > 16)
	}
	return false
}

func (f *briefFacts) choices(src int, t Target) []extensionChoice {
	if f.installedErr != nil {
		return nil
	}
	out := make([]extensionChoice, 0, len(f.comparedExtensions()))
	for _, e := range f.comparedExtensions() {
		c := extensionChoice{ExtensionStep: ExtensionStep{
			Extension: e.name, InstalledVersion: e.version, Path: "unknown"}}
		if f.available == nil {
			c.issues = unchecked
		} else {
			// Preserve observed absence as [] even in an incomplete inventory.
			c.TargetVersions = append([]string{}, f.available[e.name]...)
			o, known := f.offers[e.name]
			c.describe(t.Normalized().Method, o, known, f.pathErr)
		}
		if azureRestriction(src, t, e.name) {
			c.issues |= restricted
			c.Path = "Azure blocks this in-place upgrade. Verify dependencies and retained " +
				"state. " + strings.TrimPrefix(c.Path, "carried: ")
		}
		c.Blocker = c.issues&restricted != 0 ||
			(f.comparison == "" && c.issues&(unavailable|noInstallation) != 0)
		if f.comparison != "" && !c.Blocker && c.issues&unavailable != 0 && c.detail == "" {
			c.Path = "Missing on the comparison member. Verify deployment availability."
		}
		out = append(out, c)
	}
	return out
}

func (c extensionChoice) peerEvidence() string {
	if len(c.TargetVersions) == 0 {
		return "The package has no fresh installation versions"
	}
	return "The target offers " + strings.Join(c.TargetVersions, ", ")
}

func (c *extensionChoice) describe(method string, o extensionOffer, known bool, pathErr error) {
	switch {
	case !known && len(c.TargetVersions) == 0:
		c.issues = unavailable
		c.Path = "not offered by the target. Verify package support before upgrading"
	case o.noControl:
		c.issues = missingFiles
		c.Path = "target has " + o.receiver +
			" but lacks package files. Verify support on a copy"
		if method == PGUpgrade {
			c.issues |= unavailable
		}
		c.detail = c.Path
	case method != PGUpgrade && o.receiver != "":
		if o.receiver != c.InstalledVersion {
			c.issues = changedVersion
		}
		c.Path = "target has " + o.receiver + ". Verify schema and version before copying"
		c.detail = c.Path
	case method != PGUpgrade:
		c.receiver(o, known)
	case known && o.preferred == "":
		c.issues = noDefault
		c.Path = c.peerEvidence() + " with no default. Check an explicit version on a copy"
		c.detail = c.Path
	case o.preferred != "" && o.preferred != c.InstalledVersion:
		c.update(o, pathErr)
	case !slices.Contains(c.TargetVersions, c.InstalledVersion):
		c.issues = changedVersion
		c.Path = c.peerEvidence() + ". Verify a supported update path and its timing on a copy"
		c.detail = c.Path
	default:
		c.Path = "carried: the target offers " + c.InstalledVersion
	}
	if method != PGUpgrade && o.receiver != "" {
		c.describeActive(o)
	}
}

func (c *extensionChoice) describeActive(o extensionOffer) {
	c.ActiveVersion = o.receiver
	if o.sourceSchema != "" && o.sourceSchema != o.peerSchema {
		c.issues |= differentSchema
		c.Path = "target has " + o.receiver
		if o.noControl {
			c.Path += " but lacks package files"
		}
		c.Path += ". The source uses schema " + pgx.Identifier{o.sourceSchema}.Sanitize() +
			" and the receiver uses " + pgx.Identifier{o.peerSchema}.Sanitize() +
			". Verify qualified names and version compatibility before copying"
	}
	if c.ActiveVersion != c.InstalledVersion {
		c.issues |= activeMismatch
		c.Path += ". Reconcile the active version with source version " +
			c.InstalledVersion + " on a copy."
	}
	c.detail = c.Path
}

func (c *extensionChoice) receiver(o extensionOffer, known bool) {
	c.prepare = true
	if o.required {
		c.issues |= needsType
	}
	if !slices.Contains(c.TargetVersions, c.InstalledVersion) ||
		(o.preferred != "" && o.preferred != c.InstalledVersion) {
		c.issues |= changedVersion
	}
	c.Path = "prepare a compatible installation before copying. " + c.peerEvidence()
	switch {
	case len(c.TargetVersions) == 0:
		c.issues |= noInstallation
		c.Path = "no fresh installation available. Obtain a compatible package before copying"
	case known && o.preferred == "":
		c.issues |= noDefault
		c.Path += " with no default. Choose a version explicitly"
	case o.preferred != "":
		c.Path += " and defaults to " + o.preferred
	}
	if o.required {
		c.Path += ". A source column needs this extension's type"
	}
	c.detail = c.Path
}

func (c *extensionChoice) update(o extensionOffer, err error) {
	c.issues = changedVersion
	switch {
	case err != nil:
		c.issues |= unchecked
		c.Path = "unknown update path to " + o.preferred + ". Check it on a copy"
	case !o.linked:
		c.issues |= noUpdatePath
		c.Path = "no update path to " + o.preferred
		if !o.pair {
			c.Path += " in the listed script versions"
		}
		c.Path += ". Verify support for the retained version on a copy"
	default:
		c.issues |= foundPath
		route := o.path
		if route == "" {
			route = "to " + o.preferred
		}
		c.Path = "update path " + route + " found. Check direction and rehearse on a copy first"
	}
	c.detail = c.Path
}

// Promote the first example of each issue. Non-overflow lists retain catalog order.
func examples(items []extensionChoice, limit int) []extensionChoice {
	if len(items) <= limit {
		return items
	}
	out := slices.Clone(items)
	var seen extensionIssue
	next := 0
	for i, item := range items {
		kinds := item.issues
		if item.prepare {
			kinds |= prepareReceiver
		}
		if kinds&^seen == 0 {
			continue
		}
		seen |= kinds
		out[next], out[i] = out[i], out[next]
		next++
	}
	return out
}

func extensionSection(rep Report, f briefFacts, choices []extensionChoice) ExtensionSection {
	out := ExtensionSection{Items: []ExtensionStep{}}
	why, err := f.comparisonGap()
	switch {
	case f.installedErr != nil:
		out.Section = unknownSection("the installed extensions could not be read", f.installedErr)
		return out
	case len(f.installed) == 0 && f.availableWhy != "":
		out.Section = Section{State: SectionUnknown, Reason: f.availableWhy}
		return out
	case len(f.installed) == 0:
		out.Section = Section{State: SectionKnown,
			Reason: "no extensions beyond plpgsql are installed"}
		return out
	case f.available == nil:
		out.Section = Section{State: SectionUnknown, Reason: f.availableWhy}
	case err != nil:
		out.Section = Section{State: SectionUnknown, Reason: why, SQLState: sqlState(err)}
	default:
		out.Section = Section{State: SectionKnown, Reason: "read from target_database " +
			rep.TargetDatabase}
	}
	out.Total = f.inventoryTotal()
	u2, _ := rep.Check("U2")
	var active, missing bool
	for _, item := range choices {
		out.Items = append(out.Items, item.ExtensionStep)
		active = active || item.issues&activeMismatch != 0
		missing = missing || (u2.Incomplete && !item.Blocker && f.available != nil &&
			item.issues&(foundPath|noUpdatePath|noDefault|noInstallation) == 0 &&
			!slices.Contains(item.TargetVersions, item.InstalledVersion))
	}
	if active {
		out.State = SectionUnknown
		out.Reason += " " + activeGap
	} else if missing {
		out.State = SectionUnknown
		out.Reason += " Verify each missing update path on a disposable copy."
	}
	if f.comparison != "" {
		out.Reason += " " + f.comparison
	}
	if out.Total > len(out.Items) {
		out.State = SectionUnknown
		out.Reason += " " + f.inventoryLimit()
	}
	return out
}
