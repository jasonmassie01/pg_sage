package upgradecheck

import (
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// providerAzure is the cloud_environment value of Azure Database for
// PostgreSQL, whose in-place upgrade precheck refuses hypopg (R4 §2.1).
const providerAzure = "azure"

// newBrief composes the brief from one run and the facts read with it.
func newBrief(rep Report, f briefFacts, opts BriefOptions) Brief {
	now := rep.CheckedAt
	provider := rep.Target.Provider
	b := Brief{Database: rep.Database, Method: rep.Target.Method, Provider: provider,
		TargetDatabase: rep.TargetDatabase, BuiltAt: now,
		Source: BriefVersion{Major: rep.SourceMajor, VersionNum: rep.SourceVersionNum,
			Support: supportState(provider, rep.SourceMajor, now)},
		Target: BriefVersion{Major: rep.Target.Major,
			Support: supportState(provider, rep.Target.Major, now)}}
	if rep.Target.Major >= 19 {
		if c, ok := rep.Check("U6"); ok {
			b.Settings = &c
		}
		if opts.NewestOfferedMajor <= 0 && provider != "" && provider != pgversion.Community {
			b.TargetAvailability = "Confirm that your provider offers PostgreSQL " +
				strconv.Itoa(b.Target.Major) + " for this database before planning a cutover."
		}
	}
	b.ExtensionPath = extensionSection(rep, f)
	b.SlotPlan = slotSection(rep, opts)
	b.CollationReindex = reindexSection(rep, f)
	var gaps []string
	if b.CollationReindex.State == SectionUnknown {
		gaps = append(gaps, "U5")
	}
	if b.TargetAvailability != "" {
		gaps = append(gaps, "U7")
	}
	b.Blockers = blockerSection(rep, b.ExtensionPath, gaps...)
	b.QueryTime = queryTimeSection(f)
	b.CostOfWaiting = costOfWaiting(b, opts.Rate)
	b.Checklist = checklist(b)
	b.Hash = briefHash(b)
	return b
}

// sqlState is err's SQLSTATE, or "".
func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func unknownSection(why string, err error) Section {
	s := Section{State: SectionUnknown, Reason: why}
	if err != nil {
		s.Reason += ": " + err.Error()
		s.SQLState = sqlState(err)
	}
	return s
}

// A partial or missing dependency cannot support a clean summary. The
// extension path and reindex inventory also carry source-specific evidence.
func blockerSection(rep Report, ext ExtensionSection, gaps ...string) BlockerSection {
	out := BlockerSection{Section: Section{State: SectionKnown}, Items: []Blocker{}}
	for _, spec := range checks() {
		c, ok := rep.Check(spec.id)
		if !ok || c.Status == Unknown || c.Status == "" || c.Incomplete || c.SQLState != "" ||
			slices.Contains(gaps, spec.id) || (spec.id == "U2" && ext.State != SectionKnown) {
			out.Unknown = append(out.Unknown, spec.id)
		}
		if spec.id == "U2" {
			c = extensionBlocker(rep, ext, c)
		}
		if c.Status == Block {
			out.Items = append(out.Items, Blocker{Check: spec.id, Title: c.Title,
				Reason: c.Reason, Total: c.Total})
		}
	}
	out.Summary = NoBlockersFound
	out.Reason = "every check that blocks the upgrade, from this run"
	if n := len(out.Items); n > 0 {
		out.Summary = strconv.Itoa(n) + " blockers"
	}
	if len(out.Unknown) > 0 {
		out.State = SectionUnknown
		out.Reason = "Unverified checks include " + strings.Join(out.Unknown, ", ") + "."
		out.Summary = "Checks incomplete"
		if len(out.Items) > 0 {
			out.Summary += ". Confirmed blockers: " + strconv.Itoa(len(out.Items))
		}
	}
	return out
}

func extensionBlocker(rep Report, ext ExtensionSection, c Check) Check {
	var refused []string
	azure := hypoPGBlocksInPlace(rep, ext)
	for _, e := range ext.Items {
		if e.Blocker || (azure && e.Extension == "hypopg") {
			refused = append(refused, e.Extension)
		}
	}
	if len(refused) == 0 || (c.Status == Block && c.Reason != "" && !azure) {
		return c
	}
	c.Status, c.Total = Block, len(refused)
	c.Title = "Resolve extension requirements for " + named(refused)
	c.Reason = "Check the extension paths below before upgrading."
	if azure {
		c.Reason += " Azure's in-place precheck refuses hypopg. Drop it before " +
			"the upgrade and create it again afterwards."
	}
	return c
}

func hypoPGBlocksInPlace(rep Report, ext ExtensionSection) bool {
	if rep.Target.Provider != providerAzure || rep.Target.Method != PGUpgrade {
		return false
	}
	return slices.ContainsFunc(ext.Items, func(e ExtensionStep) bool {
		return e.Extension == "hypopg"
	})
}

func extensionSection(rep Report, f briefFacts) ExtensionSection {
	out := ExtensionSection{Items: []ExtensionStep{}}
	switch {
	case f.installedErr != nil:
		out.Section = unknownSection("the installed extensions could not be read",
			f.installedErr)
		return out
	case len(f.installed) == 0:
		out.Section = Section{State: SectionKnown,
			Reason: "no extensions beyond plpgsql are installed"}
		return out
	case f.available == nil:
		out.Section = Section{State: SectionUnknown, Reason: f.availableWhy}
		for _, e := range f.installed {
			out.Items = append(out.Items, ExtensionStep{Extension: e.name,
				InstalledVersion: e.version, Path: "unknown"})
		}
		return out
	}
	out.Section = Section{State: SectionKnown, Reason: "read from target_database " +
		rep.TargetDatabase}
	for _, e := range f.installed {
		out.Items = append(out.Items, extensionStep(e, f.available[e.name], rep))
	}
	return out
}

func extensionStep(e extension, versions []string, rep Report) ExtensionStep {
	step := ExtensionStep{Extension: e.name, InstalledVersion: e.version,
		TargetVersions: append([]string{}, versions...)}
	switch {
	case len(versions) == 0:
		step.Blocker = true
		step.Path = "not offered by the target: install it there first, or drop it"
	case slices.Contains(versions, e.version):
		step.Path = "carried: the target offers " + e.version
	default:
		step.Path = "update after the upgrade: ALTER EXTENSION " + e.name +
			" UPDATE (the target offers " + strings.Join(versions, ", ") + ")"
	}
	if e.name == "hypopg" && rep.Target.Provider == providerAzure &&
		rep.Target.Method == PGUpgrade {
		step.Blocker = true
		step.Path = "drop before Azure's in-place upgrade and re-create after"
	}
	return step
}

func slotSection(rep Report, opts BriefOptions) SlotSection {
	out := SlotSection{Items: []SlotStep{}}
	u3, ok := rep.Check("U3")
	if !ok || u3.Status == Unknown || u3.Incomplete {
		out.Section = Section{State: SectionUnknown, Reason: u3.Reason, SQLState: u3.SQLState}
	} else {
		out.Section = Section{State: SectionKnown, Reason: u3.Reason}
	}
	out.Total = u3.Total
	for _, r := range u3.Rows {
		s := SlotStep{Kind: r["kind"], Plugin: r["plugin"]}
		if s.Kind == "subscription" {
			s.Name, s.Consumer = r["subscription"], "this database (subscriber)"
			if enabled, err := strconv.ParseBool(r["enabled"]); err == nil {
				s.Enabled = &enabled
			}
			s.Step = subscriberStep(rep, s.Enabled)
		} else {
			s.Name, s.Consumer = r["slot"], slotConsumer(r["slot"], opts)
			s.Step = slotPlanStep(rep)
		}
		out.Items = append(out.Items, s)
	}
	return out
}

// slotConsumer is the confirmed slot_consumer fact's consumer of slot.
func slotConsumer(slot string, opts BriefOptions) string {
	if opts.SlotConsumersErr != nil {
		return "unknown: the slot_consumer facts could not be read: " +
			opts.SlotConsumersErr.Error()
	}
	if c, ok := opts.SlotConsumers[slot]; ok {
		return c
	}
	subjects := make([]string, 0, len(opts.SlotConsumers))
	for s := range opts.SlotConsumers {
		subjects = append(subjects, s)
	}
	slices.Sort(subjects) // the first matching subject, deterministically
	for _, s := range subjects {
		if ok, err := path.Match(s, slot); err == nil && ok {
			return opts.SlotConsumers[s]
		}
	}
	return "unknown: no confirmed slot_consumer fact names it"
}

func subscriberStep(rep Report, enabled *bool) string {
	var preparation string
	switch {
	case rep.Target.Method != PGUpgrade:
		preparation = "Preserve the upstream publisher unless its move is confirmed. " +
			"Verify synchronization on the new subscriber."
	case rep.SourceMajor < 17:
		preparation = "Plan to refresh or recreate this subscription. " +
			"pg_upgrade does not keep table sync state from this source."
	default:
		preparation = "Verify table sync states, the subscription's replication origin " +
			"and origin capacity on the target."
	}
	switch {
	case enabled == nil:
		return preparation + " Verify the intended enabled state before cutover."
	case !*enabled:
		return "Disabled. Keep it disabled. " + preparation
	default:
		return "Enabled. " + preparation + " Confirm replication resumes after cutover."
	}
}

func slotPlanStep(rep Report) string {
	src := "PostgreSQL " + strconv.Itoa(rep.SourceMajor)
	switch {
	case rep.Target.Method != PGUpgrade:
		return "recreate the slot on the new primary at switchover and redirect the " +
			"consumer (it may re-snapshot)"
	case rep.SourceMajor >= 17 && rep.Target.Major >= 19:
		return "Drain WAL and verify the consumer resumes after pg_upgrade. " +
			"Check wal_level (replica or logical) and verify that the target has " +
			"the plugin installed and trusted in output_plugin_libraries."
	case rep.SourceMajor >= 17:
		return "Drain WAL and verify the slot is usable. Confirm wal_level=logical, " +
			"plugin availability and max_replication_slots on the destination. " +
			pluginTrustCheck + " Verify the consumer resumes after pg_upgrade."
	}
	return "drop and recreate after, consumer re-snapshots: drain the consumer, drop " +
		"the slot before pg_upgrade (it does not carry slots from " + src + ") and " +
		"recreate it after; or use blue/green to keep the consumer streaming"
}

func reindexSection(rep Report, f briefFacts) ReindexSection {
	u5, _ := rep.Check("U5")
	out := ReindexSection{Items: []ReindexStep{}, Skipped: u5.Skipped}
	out.Section = Section{State: SectionKnown, Reason: "Rehearse on the target OS too. " +
		"The source cannot report a change in the destination's collation library."}
	if f.reindexErr != nil {
		out.Section = unknownSection("Could not check indexes on changed collations", f.reindexErr)
	}
	if u5.Status == Unknown || u5.Incomplete {
		if out.State == SectionUnknown {
			out.Reason += " " + u5.Reason
		} else {
			out.Section = Section{State: SectionUnknown, Reason: u5.Reason, SQLState: u5.SQLState}
		}
	}
	boundary := textBoundary(rep.SourceMajor, rep.Target.Major)
	out.mergeTextRisks(f, u5, boundary)
	if out.StoredTotal > 0 || u5.Totals["index"] > 0 {
		out.Reason += " " + boundary
	}
	return out
}

func (out *ReindexSection) mergeTextRisks(f briefFacts, u5 Check, boundary string) {
	seen := make(map[string]int)
	out.Items = append(out.Items, f.reindex...)
	for i, r := range f.reindex {
		seen[r.Index] = i
	}
	indexRows := 0
	for _, r := range u5.Rows {
		name := r["name"]
		switch r["kind"] {
		case "stored":
			out.Stored = append(out.Stored, StoredTextStep{Column: name, Storage: r["storage"],
				Reason: storedGuidance})
		case "index":
			indexRows++
			if pos, ok := seen[name]; ok {
				if pos < len(f.reindex) {
					out.Items[pos].Reason += ". " + boundary
				}
				continue
			}
			seen[name] = len(out.Items)
			if len(out.Items) < MaxRows {
				out.Items = append(out.Items, ReindexStep{Action: ReindexAction,
					Index: name, Reason: boundary})
			}
		}
	}
	out.StoredTotal = max(u5.Totals["stored"], len(out.Stored))
	drift, text := max(f.reindexTotal, len(f.reindex)), max(u5.Totals["index"], indexRows)
	out.Total = max(len(seen), drift, text)
	if drift > 0 && text > 0 && (drift > len(f.reindex) || text > indexRows) {
		// The hidden tail may contain the same indexes. Never add sample counts
		// to one full count as though the sets were disjoint.
		out.AtLeast = true
	}
}
