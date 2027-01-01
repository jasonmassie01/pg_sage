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
	if c, ok := rep.Check("U1"); ok {
		b.ReplicaIdentity = &c
	}
	if settings, ok := rep.Check("U6"); ok {
		if action := settings.restore; action != nil {
			settings.Title, settings.Reason = action.Title, action.Reason
			settings.restore = nil
		}
		settings.routinesRead = false
		settings.defaultsUnread, settings.verifyLockFile = false, false
		b.Settings = &settings
	}
	b.PG19Objects = rep.PG19Objects
	b.ClusterSettings = rep.ClusterSettings
	if opts.NewestOfferedMajor <= 0 && provider != "" && provider != pgversion.Community {
		b.TargetAvailability = "Confirm that your provider offers PostgreSQL " +
			strconv.Itoa(b.Target.Major) + " for this database before planning a cutover."
	}
	choices := f.choices(rep.SourceMajor, rep.Target)
	b.ExtensionPath = extensionSection(rep, f, choices)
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
	u5, _ := rep.Check("U5")
	b.Checklist = checklist(b, choices)
	b.planTextReview(u5.textReminder(rep))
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
			item := Blocker{Check: spec.id, Title: c.Title, Reason: c.Reason, Total: c.Total}
			if c.restore != nil {
				item = *c.restore
			}
			out.Items = append(out.Items, item)
		}
	}
	rep.objectBlockers(&out)
	rep.ClusterSettings.addTo(&out)
	out.Summary = NoBlockersFound
	out.Reason = "every check that blocks the upgrade, from this run"
	if n := len(out.Items); n > 0 {
		out.Summary = plural(n, "blocker")
	}
	if len(out.Unknown) > 0 {
		out.State = SectionUnknown
		out.Reason = verificationReason(rep, out.Unknown)
		out.Summary = "Checks incomplete"
		if n := len(out.Items); n > 0 {
			out.Summary += " with " + plural(n, "confirmed blocker")
		}
	}
	return out
}

func verificationReason(rep Report, keys []string) string {
	var missing []string
	for _, key := range keys {
		c, ok := rep.Check(key)
		if !ok || key == objects19Key || key == clusterSettingsKey {
			missing = append(missing, unknownCheckNames([]string{key}))
			continue
		}
		title := c.Title
		if c.restore != nil {
			title = c.restore.Title
		}
		missing = append(missing, strings.TrimSpace(key+" "+title))
		if c.verifyLockFile {
			missing = append(missing, "the active lock setting against the file for the next start")
		}
	}
	return "Verify " + strings.Join(missing, ", ") + " before upgrading."
}

func extensionBlocker(rep Report, ext ExtensionSection, c Check) Check {
	var refused, restricted []string
	for _, e := range ext.Items {
		if e.Blocker {
			refused = append(refused, e.Extension)
			if azureRestriction(rep.SourceMajor, rep.Target, e.Extension) {
				restricted = append(restricted, e.Extension)
			}
		}
	}
	if len(restricted) > 0 {
		c.Title = "Azure in-place upgrade restrictions for " + named(restricted)
		if c.Status != Block {
			c.Incomplete = c.Incomplete || c.Status == Unknown
			c.Status, c.Total, c.Reason = Block, len(restricted), azureReason
		}
		return c
	}
	if len(refused) == 0 || (c.Status == Block && c.Total > 0 && c.Reason != "") {
		return c
	}
	if c.Status != Block || c.Reason == "" {
		c.Reason = "Check the extension paths below before upgrading."
	}
	c.Status, c.Total = Block, max(c.Total, len(refused))
	c.Title = "Resolve extension requirements for " + named(refused)
	return c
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
	boundary := u5.textChange(rep.SourceMajor, rep.Target.Major)
	out.mergeTextRisks(f, u5, boundary)
	out.addDrift(u5)
	readOK := f.reindexErr == nil && !u5.inventoryGap &&
		u5.SQLState == "" && (u5.Status == Warn || u5.Status == Pass) &&
		(!u5.Incomplete || out.ReviewTotal > 0)
	out.InventoryComplete = readOK && u5.Total <= len(u5.Rows) &&
		out.Total <= len(out.Items) && !out.AtLeast
	// A sample cap cannot invalidate the independent key proof. A failed
	// catalog read does leave the scope uncertain, even for a visible key.
	if !readOK {
		for i := range out.Items {
			out.Items[i].Action = verifyTextIndex
		}
	}
	if (out.StoredTotal > 0 || u5.Totals["index"] > 0) && !strings.Contains(out.Reason, boundary) {
		out.Reason += " " + boundary
	}
	if u5.textReminder(rep) && !u5.Incomplete && u5.Status != Unknown {
		out.Reason += " " + textScope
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
		case "review":
			kind := r["object_type"]
			out.Review = append(out.Review, TextReview{Name: name, Kind: kind,
				Reason: textReviewAdvice(kind)})
		case "stored":
			out.Stored = append(out.Stored, StoredTextStep{Column: name, Storage: r["storage"],
				Reason: storedGuidance})
		case "index":
			indexRows++
			if pos, ok := seen[name]; ok {
				if pos < len(f.reindex) {
					out.Items[pos].Action = verifyTextIndex
					out.Items[pos].Reason += ". " + boundary
				}
				continue
			}
			seen[name] = len(out.Items)
			if len(out.Items) < MaxRows {
				out.Items = append(out.Items, ReindexStep{Action: verifyTextIndex,
					Index: name, Reason: boundary})
			}
		}
	}
	out.ReviewTotal = max(u5.Totals["review"], len(out.Review))
	out.StoredTotal = max(u5.Totals["stored"], len(out.Stored))
	drift, text := max(f.reindexTotal, len(f.reindex)), max(u5.Totals["index"], indexRows)
	out.Total = max(len(seen), drift, text)
	if drift > 0 && text > 0 && (drift > len(f.reindex) || text > indexRows) {
		// The hidden tail may contain the same indexes. Never add sample counts
		// to one full count as though the sets were disjoint.
		out.AtLeast = true
	}
}
