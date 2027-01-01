package upgradecheck

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// drill-02c: after a major upgrade the producer proposes a plan of typed
// steps: ANALYZE of every table (ordered by the stored brief's query-time
// share, the rest by size), then a reindex of each brief-listed index
// whose collation version now differs. These are the pure parts; the
// producer's reads, its store and its concurrency are in
// postupgrade_db_test.go.

func versionEventOf(id string) changefeed.Event {
	return changefeed.Event{Kind: changefeed.KindVersionChange, EventID: id,
		OccurredAt: time.Date(2026, 11, 2, 3, 4, 0, 0, time.UTC)}
}

func TestPostUpgrade_VersionChangeOfReadsOnlyMajorUpgrades(t *testing.T) {
	got, ok := VersionChangeOf(versionEventOf(
		"version:major:140010->170002@2026-11-02T03:04:00Z"))
	if !ok || got.Old != 140010 || got.New != 170002 || got.NewMajor() != 17 ||
		got.EventID != "version:major:140010->170002@2026-11-02T03:04:00Z" ||
		!got.At.Equal(time.Date(2026, 11, 2, 3, 4, 0, 0, time.UTC)) {
		t.Fatalf("major 14 -> 17 = %+v, %v", got, ok)
	}
	if got, ok := VersionChangeOf(versionEventOf("version:major:90624->100003@x")); !ok ||
		got.Old != 90624 || got.NewMajor() != 10 {
		t.Fatalf("9.6 -> 10 = %+v, %v", got, ok)
	}
	for _, id := range []string{
		"version:minor:170004->170005@2026-11-02T03:04:00Z", // a minor change: nothing
		"version:major:170002->160008@x",                    // a downgrade: nothing
		"version:major:170002->170002@x",                    // no change
		"version:major:abc->170002@x", "version:major:140010->@x", "version:major:",
		"version:major:140010-170002@x", "version:major:14->17@x", "",
	} {
		if got, ok := VersionChangeOf(versionEventOf(id)); ok {
			t.Errorf("VersionChangeOf(%q) = %+v, want nothing", id, got)
		}
	}
	restart := versionEventOf("version:major:140010->170002@x")
	restart.Kind = changefeed.KindRestart
	if _, ok := VersionChangeOf(restart); ok {
		t.Error("a restart event was read as a version change")
	}
}

// sharedBrief is the stored pre-upgrade brief of database app: notes then
// orders by query-time share, and one collation-affected index.
func sharedBrief() *Brief {
	return &Brief{Database: "app", Target: BriefVersion{Major: 17},
		QueryTime: QueryTimeSection{Section: Section{State: SectionKnown}, Total: 2,
			Items: []TableShare{
				{Table: "public.notes", Share: 0.6, QueryIDs: []int64{11, 12}},
				{Table: "public.orders", Share: 0.3, QueryIDs: []int64{13}},
				{Table: "public.gone", Share: 0.1, QueryIDs: []int64{14}},
			}},
		CollationReindex: ReindexSection{Section: Section{State: SectionKnown}, Total: 1,
			Items: []ReindexStep{{Action: ReindexAction, Index: "public.notes_a",
				Table: "public.notes", Collations: []string{"en-US-x-icu"}}}}}
}

func baseInput() postUpgradeInput {
	in := postUpgradeInput{Database: "app", DatabaseID: ptrTo(3),
		Change: VersionChange{EventID: "version:major:140010->170002@x", Old: 140010,
			New: 170002},
		Brief: sharedBrief(),
		Tables: []LiveTable{
			{Name: "public.small", Bytes: 1 << 10, CanMaintain: true},
			{Name: "public.orders", Bytes: 1 << 30, CanMaintain: true},
			{Name: "public.logs", Bytes: 5 << 30, CanMaintain: true},
			{Name: "public.notes", Bytes: 10 << 20, CanMaintain: true},
			{Name: "public.mid", Bytes: 1 << 10, CanMaintain: true},
		},
		Reindex: []LiveIndex{{Index: "public.notes_a", Table: "public.notes",
			PlainTextKey: `a COLLATE pg_catalog."en-US-x-icu"`, Collation: "en-US-x-icu",
			DatabaseOID: 17, OID: 221, Node: 222, CanMaintain: true}},
		Fallback: []int64{99},
	}
	for i := range in.Tables {
		in.Tables[i].OID = uint32(101 + i)
		in.Tables[i].DatabaseOID = 17
		in.Tables[i].Node = uint32(201 + i)
	}
	return in
}

func ptrTo[T any](v T) *T { return &v }

func TestPostUpgradeBuild_MajorChangeFrom14To17HasTwoPhases(t *testing.T) {
	d := buildPostUpgrade(baseInput())
	p := d.Plan
	names := []string{"notes", "orders", "logs", "mid", "small"}
	checkStatistics(t, d, names, 1)
	if !slices.Equal(p.Steps[0].TargetQueryIDs, []int64{11, 12}) ||
		!slices.Equal(p.Steps[1].TargetQueryIDs, []int64{13}) ||
		!slices.Equal(p.Steps[2].TargetQueryIDs, []int64{99}) {
		t.Fatalf("workload crossed targets or used a dropped table: %+v", p.Steps)
	}
	r := p.Steps[5]
	if r.Ordinal != 6 || r.ActionType != ReindexAction ||
		r.ProposedSQL != "REINDEX INDEX CONCURRENTLY public.notes_a" ||
		r.RollbackSQL != r.ProposedSQL || !slices.Equal(r.TargetQueryIDs, []int64{11, 12}) ||
		r.OnRegressed != changeplan.ActionHaltAsk {
		t.Fatalf("last step = %+v, want reindex of public.notes_a on notes' queries", r)
	}
	if p.Origin != changeplan.OriginGenerator || p.OriginRef != "post_upgrade:app:170002" ||
		p.Status != changeplan.StatusProposed || p.DatabaseID == nil || *p.DatabaseID != 3 ||
		!strings.Contains(p.Goal, "PostgreSQL 17") || p.CreatedBy == "" {
		t.Fatalf("plan = %+v", p)
	}
	if len(d.Operator) != 0 || len(d.Skipped) != 0 {
		t.Fatalf("operator %v skipped %v, want none", d.Operator, d.Skipped)
	}
}

// withFindings gives step n finding id n, as the producer does after it
// raises the findings.
func withFindings(p changeplan.Plan) changeplan.Plan {
	for i := range p.Steps {
		p.Steps[i].FindingID = ptrTo(int64(i + 1))
	}
	return p
}

// allResolver resolves every finding and reports no target calls.
type allResolver struct{}

func (allResolver) FindingExists(context.Context, int64) (bool, error) { return true, nil }
func (allResolver) EvidenceExists(context.Context, string, string) (bool, error) {
	return false, nil
}
func (allResolver) TargetCalls(context.Context, []int64, time.Duration) (int64, error) {
	return 0, nil
}
func (allResolver) SettingExists(context.Context, string) (bool, error)      { return true, nil }
func (allResolver) ManagedChangeExists(context.Context, int64) (bool, error) { return true, nil }

func assertValid(t *testing.T, p changeplan.Plan) {
	t.Helper()
	for i := range p.Steps {
		p.Steps[i] = p.Steps[i].WithDefaults()
	}
	problems, err := changeplan.Validate(context.Background(), p, allResolver{})
	if err != nil || len(problems) > 0 {
		t.Fatalf("Validate = %v, %v; want a clean plan", problems, err)
	}
}

func TestPostUpgradeBuild_NoCollationListEndsWithStatistics(t *testing.T) {
	in := baseInput()
	in.Brief.CollationReindex = ReindexSection{Section: Section{State: SectionKnown}}
	checkStatistics(t, buildPostUpgrade(in), []string{"notes", "orders", "logs", "mid", "small"}, 0)
}

func TestPostUpgradeBuild_NoBriefOrdersBySizeWithLiveTargets(t *testing.T) {
	in := baseInput()
	in.Brief = nil
	d := buildPostUpgrade(in)
	checkStatistics(t, d, []string{"logs", "orders", "notes", "mid", "small"}, 0)
	for _, a := range d.Plan.Steps {
		if !slices.Equal(a.TargetQueryIDs, []int64{99}) {
			t.Fatalf("step = %q on %v, want live top queries", a.ProposedSQL, a.TargetQueryIDs)
		}
	}
	in.Fallback = nil
	d = buildPostUpgrade(in)
	if len(d.Plan.Steps) != 0 || len(d.Operator) != 2 ||
		!strings.Contains(d.Operator[0], "vacuumdb --analyze-in-stages") ||
		!strings.Contains(d.Operator[0], "no target queries") ||
		!strings.Contains(d.Operator[1], "public.notes_a") ||
		strings.Contains(d.Operator[1], "REINDEX") {
		t.Fatalf("no targets: plan %+v operator %v, want statistics and drift reviews",
			d.Plan, d.Operator)
	}
}

func TestPostUpgradeBuild_EmptyInputsProposeNothing(t *testing.T) {
	d := buildPostUpgrade(postUpgradeInput{Database: "app",
		Change: VersionChange{Old: 140010, New: 170002}})
	if len(d.Plan.Steps) != 0 || len(d.Findings) != 0 {
		t.Fatalf("no tables, no brief = %+v, want no steps", d)
	}
	in := baseInput()
	in.Tables, in.Reindex = nil, nil
	if d := buildPostUpgrade(in); len(d.Plan.Steps) != 0 {
		t.Fatalf("no live tables = %+v, want no steps", d.Plan)
	}
}

func TestPostUpgradeBuild_Target18SkipsAnalyze(t *testing.T) {
	for _, tc := range []struct {
		newVersion int
		analyze    bool
	}{{170009, true}, {180000, false}, {180003, false}, {190001, false}} {
		in := baseInput()
		in.Change.New = tc.newVersion
		d := buildPostUpgrade(in)
		hasAnalyze := len(d.Plan.Steps) > 0 && d.Plan.Steps[0].ActionType == "analyze_table"
		if hasAnalyze != tc.analyze {
			t.Fatalf("target %d: ANALYZE step %v, want %v", tc.newVersion, hasAnalyze,
				tc.analyze)
		}
		if tc.analyze {
			continue
		}
		if len(d.Plan.Steps) != 1 || d.Plan.Steps[0].ActionType != ReindexAction ||
			d.Plan.Steps[0].Ordinal != 1 || len(d.Plan.Edges) != 0 {
			t.Fatalf("target %d: plan %+v, want the reindex alone", tc.newVersion, d.Plan)
		}
		if len(d.Skipped) != 1 || !strings.Contains(d.Skipped[0], StatisticsCarriedOver) {
			t.Fatalf("target %d: skipped %v, want %q", tc.newVersion, d.Skipped,
				StatisticsCarriedOver)
		}
		assertValid(t, withFindings(d.Plan))
	}
}

func TestPostUpgradeBuild_ReindexOnlyBriefListedIndexesThatStillDiffer(t *testing.T) {
	in := baseInput()
	in.Reindex = []LiveIndex{{Index: "public.other", Table: "public.orders",
		CanMaintain: true}}
	d := buildPostUpgrade(in)
	checkStatistics(t, d, []string{"notes", "orders", "logs", "mid", "small"}, 0)
}

func TestPostUpgradeBuild_WithoutRightsTheStepsAreOperatorText(t *testing.T) {
	in := baseInput()
	in.Tables[1].CanMaintain = false // public.orders
	in.Reindex[0].CanMaintain = false
	d := buildPostUpgrade(in)
	checkStatistics(t, d, []string{"notes", "logs", "mid", "small"}, 0)
	text := strings.Join(d.Operator, "\n")
	if !strings.Contains(text, "vacuumdb --analyze-in-stages") ||
		!strings.Contains(text, "1 table") ||
		!strings.Contains(text, "REINDEX INDEX CONCURRENTLY public.notes_a") {
		t.Fatalf("operator = %v, want vacuumdb for 1 table and the reindex text", d.Operator)
	}
	for i := range in.Tables {
		in.Tables[i].CanMaintain = false
	}
	if d := buildPostUpgrade(in); len(d.Plan.Steps) != 0 || len(d.Operator) != 2 {
		t.Fatalf("no rights at all: plan %+v operator %v, want operator text only",
			d.Plan, d.Operator)
	}
}

func TestPostUpgradeBuild_StepBoundKeepsFiftyAndNamesTheRest(t *testing.T) {
	in := baseInput()
	in.Brief.CollationReindex.Items = nil
	in.Reindex = nil
	for i := range 60 {
		name := fmt.Sprintf("public.ix_%02d", i)
		in.Brief.CollationReindex.Items = append(in.Brief.CollationReindex.Items,
			ReindexStep{Action: ReindexAction, Index: name, Table: "public.notes"})
		in.Reindex = append(in.Reindex, LiveIndex{Index: name, Table: "public.notes",
			PlainTextKey: `a COLLATE pg_catalog."en-US-x-icu"`, Collation: "en-US-x-icu",
			DatabaseOID: 17, OID: uint32(301 + i), Node: uint32(401 + i), CanMaintain: true})
	}
	d := buildPostUpgrade(in)
	if len(d.Plan.Steps) != 50 || len(d.Plan.Edges) != 49 {
		t.Fatalf("steps %d edges %d, want 50 and 49", len(d.Plan.Steps), len(d.Plan.Edges))
	}
	text := strings.Join(d.Operator, "\n")
	if !strings.Contains(text, "public.ix_45") || strings.Contains(text, "public.ix_44") {
		t.Fatalf("operator = %v, want the 15 indexes past the bound (ix_45..ix_59)",
			d.Operator)
	}
	assertValid(t, withFindings(d.Plan))
}

func TestPostUpgradeBuild_ALongTableListRetainsEveryIdentity(t *testing.T) {
	in := baseInput()
	in.Tables = nil
	in.Reindex = nil
	for i := range 800 {
		in.Tables = append(in.Tables, LiveTable{OID: uint32(i + 1),
			DatabaseOID: 17, Node: uint32(201 + i),
			Name:  fmt.Sprintf("public.t_%04d", i),
			Bytes: int64(i), CanMaintain: true})
	}
	d := buildPostUpgrade(in)
	if len(d.Plan.Steps) == 0 {
		t.Fatalf("800 tables: no step, operator %v", d.Operator)
	}
	// A single statistics phase must retain every target and its workload order.
	var names []string
	for i := range 800 {
		names = append(names, fmt.Sprintf("t_%04d", 799-i))
	}
	checkStatistics(t, d, names, 0)
	if len(d.Operator) != 0 || d.Plan.RefreshCount() != 800 {
		t.Fatalf("unexpected overflow or ungrouped refresh: %v", d.Operator)
	}
	assertValid(t, withFindings(d.Plan))
}

func TestPostUpgradeBuild_TablesAboveTheAnalyzeSizeBoundAreOperatorText(t *testing.T) {
	in := baseInput()
	in.MaxTableBytes = 1 << 30 // public.orders is exactly at it, public.logs above
	d := buildPostUpgrade(in)
	checkStatistics(t, d, []string{"notes", "orders", "mid", "small"}, 1)
	text := strings.Join(d.Operator, "\n")
	if !strings.Contains(text, "1 table above tuner.analyze_max_table_mb") ||
		!strings.Contains(text, "vacuumdb --analyze-in-stages") {
		t.Fatalf("operator = %v, want vacuumdb text for the 1 table above the bound",
			d.Operator)
	}
	in.MaxTableBytes = 0 // no bound
	d = buildPostUpgrade(in)
	checkStatistics(t, d, []string{"notes", "orders", "logs", "mid", "small"}, 1)
	if len(d.Operator) != 0 {
		t.Fatalf("no size bound: operator %v, want every table", d.Operator)
	}
	in.MaxTableBytes = 1 // every table is above it
	if d := buildPostUpgrade(in); len(d.Plan.Steps) != 1 ||
		d.Plan.Steps[0].ActionType != ReindexAction {
		t.Fatalf("all above the bound: %+v, want the reindex step alone", d.Plan.Steps)
	}
}

func TestPostUpgradeBuild_TargetsAreBoundedAndDeduplicated(t *testing.T) {
	in := baseInput()
	in.Brief.QueryTime.Items = nil
	for i := range 30 {
		in.Brief.QueryTime.Items = append(in.Brief.QueryTime.Items, TableShare{
			Table: "public.notes", Share: 0.01, QueryIDs: []int64{int64(i % 25), 7}})
	}
	d := buildPostUpgrade(in)
	got := d.Plan.Steps[0].TargetQueryIDs
	seen := map[int64]bool{}
	for _, id := range got {
		seen[id] = true
	}
	if len(got) != maxPostUpgradeTargets || len(seen) != len(got) || got[0] != 0 {
		t.Fatalf("targets = %v, want %d distinct", got, maxPostUpgradeTargets)
	}
}

func TestNewPostUpgrade_RefusesMissingDependencies(t *testing.T) {
	if _, err := NewPostUpgrade(PostUpgradeOptions{}); err == nil ||
		!strings.Contains(err.Error(), "pool") {
		t.Fatalf("no deps = %v, want an error naming the pool", err)
	}
}
