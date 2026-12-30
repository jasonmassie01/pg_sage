package upgradecheck

import (
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// providerAzure identifies Azure Database for PostgreSQL.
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
	choices := f.choices(rep.SourceMajor, rep.Target)
	b.ExtensionPath = extensionSection(rep, f, choices)
	b.Blockers = blockerSection(rep, choices)
	if tables, ok := rep.Check("U1"); ok {
		b.ReplicaIdentity = &tables
	}
	if settings, ok := rep.Check("U6"); ok {
		if action := settings.restore; action != nil {
			settings.Title, settings.Reason = action.Title, action.Reason
			settings.restore = nil
		}
		settings.defaultsUnread, settings.verifyLockFile = false, false
		b.Settings = &settings
	}
	b.SlotPlan = slotSection(rep, opts)
	b.CollationReindex = reindexSection(rep, f)
	b.QueryTime = queryTimeSection(f)
	b.CostOfWaiting = costOfWaiting(b, opts.Rate)
	b.Checklist = checklist(b, choices)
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

func blockerSection(rep Report, choices []extensionChoice) BlockerSection {
	out := BlockerSection{Section: Section{State: SectionKnown}, Items: []Blocker{}}
	var missing []string
	for _, c := range rep.Checks {
		if c.ID == "U2" {
			c = includeRestrictions(c, choices)
		}
		if c.Status == Block {
			item := Blocker{Check: c.ID, Title: c.Title, Reason: c.Reason, Total: c.Total}
			if c.restore != nil {
				item = *c.restore
				c.Title = item.Title
			}
			out.Items = append(out.Items, item)
		}
		if c.Status == Unknown || c.Incomplete {
			out.Unknown = append(out.Unknown, c.ID)
			missing = append(missing, strings.TrimSpace(c.ID+" "+c.Title))
			if c.verifyLockFile {
				missing = append(missing, "the active lock setting against the file for the next start")
			}
		}
	}
	out.Summary = NoBlockersFound
	out.Reason = "every check that blocks the upgrade, from this run"
	if n := len(out.Items); n > 0 {
		out.Summary = plural(n, "blocker")
	}
	if len(out.Unknown) > 0 {
		out.State = SectionUnknown
		out.Reason = "Verify " + strings.Join(missing, ", ") + " before upgrading."
		out.Summary = "Checks incomplete"
		if n := len(out.Items); n > 0 {
			out.Summary += " with " + plural(n, "confirmed blocker")
		}
	}
	return out
}

// A provider restriction still matters when the peer version is unknown.
// Keep one U2 blocker and give the operator names in the first step.
func includeRestrictions(c Check, choices []extensionChoice) Check {
	var names []string
	for _, item := range choices {
		if item.issues&restricted != 0 {
			names = append(names, item.Extension)
		}
	}
	if len(names) == 0 {
		return c
	}
	c.Title = "Azure in-place upgrade restrictions for " + named(names)
	if c.Status != Block {
		c.Incomplete = c.Incomplete || c.Status == Unknown
		c.Status, c.Total, c.Reason = Block, len(names), azureReason
	}
	return c
}

func extensionSection(rep Report, f briefFacts, choices []extensionChoice) ExtensionSection {
	out := ExtensionSection{Items: []ExtensionStep{}}
	why, err := f.comparisonGap()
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
	case err != nil:
		out.Section = Section{State: SectionUnknown, Reason: why, SQLState: sqlState(err)}
	default:
		out.Section = Section{State: SectionKnown, Reason: "read from target_database " +
			rep.TargetDatabase}
	}
	if len(f.installed) > maxExtensions {
		out.State = SectionUnknown
		out.Reason = strings.TrimSpace(out.Reason + ". " + inventoryLimit())
	}
	for _, item := range choices {
		out.Items = append(out.Items, item.ExtensionStep)
	}
	return out
}

func slotSection(rep Report, opts BriefOptions) SlotSection {
	out := SlotSection{Items: []SlotStep{}}
	u3, ok := rep.Check("U3")
	if !ok || u3.Status == Unknown {
		out.Section = Section{State: SectionUnknown, Reason: u3.Reason, SQLState: u3.SQLState}
		return out
	}
	out.Section = Section{State: SectionKnown, Reason: u3.Reason}
	out.Total = u3.Total
	for _, r := range u3.Rows {
		s := SlotStep{Kind: r["kind"], Plugin: r["plugin"]}
		if s.Kind == "subscription" {
			s.Name, s.Consumer = r["subscription"], "this database (subscriber)"
		} else {
			s.Name, s.Consumer = r["slot"], slotConsumer(r["slot"], opts)
		}
		s.Step = slotPlanStep(rep, s.Kind)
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

func slotPlanStep(rep Report, kind string) string {
	src := "PostgreSQL " + strconv.Itoa(rep.SourceMajor)
	switch {
	case rep.Target.Method != PGUpgrade && kind == "subscription":
		return "repoint the subscription at the new primary at switchover"
	case rep.Target.Method != PGUpgrade:
		return "recreate the slot on the new primary at switchover and repoint the " +
			"consumer (it may re-snapshot)"
	case rep.SourceMajor >= 17 && kind == "subscription":
		return "carried by pg_upgrade from " + src + ": check it is enabled after"
	case rep.SourceMajor >= 17:
		return "carried by pg_upgrade from " + src + " once it has consumed all WAL " +
			"(the new cluster needs wal_level=logical): check the consumer resumes"
	case kind == "subscription":
		return "refresh or recreate the subscription after the upgrade: pg_upgrade from " +
			src + " does not keep its table sync state"
	}
	return "drop and recreate after, consumer re-snapshots: drain the consumer, drop " +
		"the slot before pg_upgrade (it does not carry slots from " + src + ") and " +
		"recreate it after; or use blue/green to keep the consumer streaming"
}

func reindexSection(rep Report, f briefFacts) ReindexSection {
	out := ReindexSection{Items: []ReindexStep{}}
	u5, _ := rep.Check("U5")
	switch {
	case f.reindexErr != nil:
		out.Section = unknownSection("the indexes on changed collations could not be "+
			"read", f.reindexErr)
		return out
	case u5.Status == Unknown:
		out.Section = Section{State: SectionUnknown, Reason: u5.Reason,
			SQLState: u5.SQLState}
		return out
	}
	out.Section = Section{State: SectionKnown, Reason: "indexes on collations whose " +
		"version changed, and indexes the target folds case differently for; a " +
		"collation the target's operating system changes is not seen from here"}
	out.Skipped = u5.Skipped
	out.Items = append(out.Items, f.reindex...)
	out.Total = f.reindexTotal
	listed := map[string]bool{}
	for _, r := range f.reindex {
		listed[r.Index] = true
	}
	for _, r := range u5.Rows {
		if r["kind"] != "index" || listed[r["name"]] { // one rebuild covers both reasons
			continue
		}
		out.Total++
		if len(out.Items) < MaxRows {
			out.Items = append(out.Items, ReindexStep{Action: ReindexAction,
				Index: r["name"], Reason: "PostgreSQL 18 folds case by the database's " +
					"provider for full text search and pg_trgm"})
		}
	}
	return out
}
