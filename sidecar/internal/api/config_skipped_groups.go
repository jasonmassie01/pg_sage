package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

// ReplayValidOverrides applies the stored rows to candidate, which must be
// the file layer, so that check accepts the result (RUN-01). Groups of rows
// that would break it are left out and recorded on candidate; the rows stay
// stored until a person changes them. An error means that the file layer is
// at fault. warn receives the single rows that ReplayStoredOverrides skips.
func ReplayValidOverrides(
	candidate *config.Config, rows []store.ConfigOverride,
	check func(*config.Config) error, warn func(msg string),
) ([]config.SkippedGroup, error) {
	if candidate == nil || check == nil {
		return nil, errors.New("cannot replay overrides without a config and validation check")
	}
	base := config.Clone(candidate)
	skipped, err := groupsToSkip(rows, func(kept []store.ConfigOverride) error {
		trial := config.Clone(base)
		ReplayStoredOverrides(trial, kept, nil)
		return check(trial)
	})
	if err != nil {
		return nil, err
	}
	kept := rows
	for _, s := range skipped {
		kept = rowsOutside(kept, s.Group)
	}
	ReplayStoredOverrides(candidate, kept, warn)
	candidate.SetSkippedGroups(skipped)
	return skipped, nil
}

// groupsToSkip finds the groups that make try fail: one alone if that is
// enough, else every group that breaks the result when it is added.
func groupsToSkip(
	rows []store.ConfigOverride, try func([]store.ConfigOverride) error,
) ([]config.SkippedGroup, error) {
	whole := try(rows)
	if whole == nil {
		return nil, nil
	}
	keys := groupKeys(rows)
	groups := make([]string, 0, len(keys))
	for group := range keys {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	for _, group := range groups {
		if try(rowsOutside(rows, group)) == nil {
			return []config.SkippedGroup{skippedGroup(group, keys[group], whole)}, nil
		}
	}
	var skipped []config.SkippedGroup
	var kept []store.ConfigOverride
	before := try(nil)
	for _, group := range groups {
		next := append(append([]store.ConfigOverride(nil), kept...), rowsOf(rows, group)...)
		after := try(next)
		// The file layer may already fail, for example a Slack route whose
		// address is stored: that error is not this group's.
		if after == nil || (before != nil && before.Error() == after.Error()) {
			kept, before = next, after
			continue
		}
		skipped = append(skipped, skippedGroup(group, keys[group], after))
	}
	return skipped, before
}

func skippedGroup(group string, keys []string, why error) config.SkippedGroup {
	return config.SkippedGroup{Group: group, Keys: keys,
		Reason: config.PlainReason(why), Detail: why.Error()}
}

// overrideGroup is the first part of a key; runtime state has no group.
func overrideGroup(key string) string {
	group, _, dotted := strings.Cut(key, ".")
	if !dotted {
		return ""
	}
	return group
}

func groupKeys(rows []store.ConfigOverride) map[string][]string {
	keys := map[string][]string{}
	for _, r := range rows {
		if group := overrideGroup(r.Key); group != "" {
			keys[group] = append(keys[group], r.Key)
		}
	}
	for _, list := range keys {
		sort.Strings(list)
	}
	return keys
}

func rowsOf(rows []store.ConfigOverride, group string) []store.ConfigOverride {
	var out []store.ConfigOverride
	for _, r := range rows {
		if overrideGroup(r.Key) == group {
			out = append(out, r)
		}
	}
	return out
}

func rowsOutside(rows []store.ConfigOverride, group string) []store.ConfigOverride {
	out := make([]store.ConfigOverride, 0, len(rows))
	for _, r := range rows {
		if overrideGroup(r.Key) != group {
			out = append(out, r)
		}
	}
	return out
}

// restoreWrittenGroups puts the stored rows of every ignored group that body
// writes to back onto candidate. The next start reads them together with the
// write, so they are judged together now.
func restoreWrittenGroups(
	ctx context.Context, cs *store.ConfigStore, candidate *config.Config,
	body map[string]any,
) error {
	written := map[string]bool{}
	for key := range body {
		written[overrideGroup(key)] = true
	}
	var rest []config.SkippedGroup
	restore := map[string]bool{}
	for _, s := range candidate.SkippedGroups() {
		if written[s.Group] {
			restore[s.Group] = true
		} else {
			rest = append(rest, s)
		}
	}
	if len(restore) == 0 {
		return nil
	}
	rows, err := cs.GetOverrides(ctx, 0)
	if err != nil {
		return fmt.Errorf("load the ignored settings: %w", err)
	}
	for _, r := range rows {
		if !restore[overrideGroup(r.Key)] {
			continue
		}
		if value, ok, _ := store.ReplayOverride(r.Key, r.Value); ok {
			ApplyConfigOverrideSnapshot(candidate, r.Key, value)
			applyMaskedWrites(candidate, []store.ConfigOverrideWrite{{Key: r.Key,
				Value: value}}, r.UpdatedBy, r.UpdatedAt)
		}
	}
	candidate.SetSkippedGroups(rest)
	return nil
}

// newlySkipped refuses a delete that would leave a group invalid which is in
// force now, such as an endpoint that a stored provider needs: ignoring the
// rest of the group is for rows that are already broken.
func newlySkipped(current, candidate *config.Config) error {
	known := map[string]bool{}
	for _, s := range current.SkippedGroups() {
		known[s.Group] = true
	}
	for _, s := range candidate.SkippedGroups() {
		if !known[s.Group] {
			return fmt.Errorf("%w: %w", config.ErrInvalidCandidate,
				&config.SettingError{Plain: s.Reason, Err: errors.New(s.Detail)})
		}
	}
	return nil
}

// markSkippedEntries shows the value in force for a stored setting that is
// ignored, and says that it is.
func markSkippedEntries(merged map[string]any, desired *config.Config) {
	effective := store.ConfigReadModel(desired)
	for _, s := range desired.SkippedGroups() {
		for _, key := range s.Keys {
			entry, ok := merged[key].(map[string]any)
			if !ok {
				continue
			}
			entry["skipped"] = true
			if inForce, ok := effective[key].(map[string]any); ok {
				entry["value"] = inForce["value"]
			}
		}
	}
}

// skippedResponse is the skipped array: never null.
func skippedResponse(desired *config.Config) []config.SkippedGroup {
	return append([]config.SkippedGroup{}, desired.SkippedGroups()...)
}

func logSkippedGroups(skipped []config.SkippedGroup) {
	for _, s := range skipped {
		slog.Error("stored settings are ignored", "group", s.Group, "keys", s.Keys,
			"reason", s.Detail)
	}
}
