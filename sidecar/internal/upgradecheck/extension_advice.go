package upgradecheck

import (
	"slices"
	"strings"
)

// One name can have several independent problems. Keep each kind visible
// in the short checklist and in U2 without counting a package twice.
type extensionIssue uint8

const (
	restricted extensionIssue = 1 << iota
	unavailable
	changedVersion
	noUpdatePath
	unchecked
	foundPath
)

type extensionChoice struct {
	ExtensionStep
	issues extensionIssue
	detail string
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
		switch {
		case f.available == nil:
			c.issues = unchecked
		case len(f.available[e.name]) == 0:
			c.issues = unavailable
			c.Path = "not offered by the target. Verify package support before upgrading"
		default:
			c.TargetVersions = slices.Clone(f.available[e.name])
			c.describe(t.Normalized().Method, f.offers[e.name], f.pathErr)
		}
		if azureRestriction(src, t, e.name) {
			c.issues |= restricted
			c.Path = "Azure blocks this in-place upgrade. Verify dependencies and retained " +
				"state. " + c.peerEvidence()
		}
		c.Blocker = c.issues&(unavailable|restricted) != 0
		out = append(out, c)
	}
	return out
}

func (c extensionChoice) peerEvidence() string {
	if len(c.TargetVersions) == 0 {
		return c.Path
	}
	return "The target offers " + strings.Join(c.TargetVersions, ", ")
}

func (c *extensionChoice) describe(method string, o extensionOffer, pathErr error) {
	if !slices.Contains(c.TargetVersions, c.InstalledVersion) {
		c.issues |= changedVersion
	}
	if method != PGUpgrade {
		c.receiver(o)
		return
	}
	switch {
	case o.preferred != "" && o.preferred != c.InstalledVersion:
		c.update(o, pathErr)
	case c.issues&changedVersion != 0:
		c.Path = c.peerEvidence() + ". Verify the update path on a copy first"
	default:
		c.Path = "carried: the target offers " + c.InstalledVersion
	}
}

func (c *extensionChoice) receiver(o extensionOffer) {
	if o.receiver != "" {
		if o.receiver != c.InstalledVersion {
			c.issues |= changedVersion
		}
		c.Path = "target has " + o.receiver + ". Verify schema and version before copying"
	} else {
		if o.preferred != "" && o.preferred != c.InstalledVersion {
			c.issues |= changedVersion
		}
		c.Path = "prepare a compatible installation before copying. " + c.peerEvidence()
		if o.preferred != "" {
			c.Path += " and defaults to " + o.preferred
		}
	}
	c.detail = c.Path
}

func (c *extensionChoice) update(o extensionOffer, err error) {
	different := c.issues&changedVersion != 0
	c.issues |= changedVersion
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
		c.Path = "update path to " + o.preferred + " found. Rehearse it on a copy first"
		if different && len(c.TargetVersions) == 1 && o.command != "" {
			c.Path = "update after the upgrade: " + o.command +
				" (the target offers " + o.preferred + ")"
			return
		}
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
		if item.issues&^seen == 0 {
			continue
		}
		seen |= item.issues
		out[next], out[i] = out[i], out[next]
		next++
	}
	return out
}
