package upgradecheck

import (
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const previousView = `public."z. Check ""earlier"""`

// The input inventory is supplied. The current formatter, pending storage
// and recovery on two fresh producers exercise the persisted work and preview.
func TestPG19PartitionOverlappingReviews(t *testing.T) {
	for _, mode := range []string{"shared view", "shared key", "split only"} {
		t.Run(mode, func(t *testing.T) {
			d := currentMajorStore(t)
			storeOverlappingReviews(t, d, mode)
			var preview, full string
			for tick := range 2 {
				out, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
				if err != nil || len(out.Existing)+len(out.Planned) > 0 || postUpgradePlans(t, d) != 0 {
					t.Fatalf("unexpected replay: %+v, %v", out, err)
				}
				short, work := storedPartitionAdvice(t, d)
				checkSplitRecovery(t, short, work)
				if mode == "shared key" {
					old := "Check " + strconv.Quote(previousView) + ". On an upgraded copy, check upstream"
					if strings.Count(work, old) != 1 {
						t.Errorf("lost the earlier distinct comparison: %q", work)
					}
				}
				if tick != 0 && (preview != short || full != work) {
					t.Errorf("second recovery changed advice: %q / %q", short, work)
				}
				preview, full = short, work
			}
		})
	}
}

func storeOverlappingReviews(t *testing.T, d liveDB, mode string) {
	t.Helper()
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid version event")
	}
	view := TextReview{Name: "public.a_child", Kind: "materialized view"}
	key := TextReview{Name: "public.routed", Kind: "partition key"}
	first := []TextReview{view}
	if mode == "shared key" {
		first = []TextReview{key, {Name: previousView, Kind: "materialized view"}}
	}
	in := postUpgradeInput{Change: event, Database: d.name, LiveText: &ReindexSection{
		Section: Section{State: SectionUnknown}, InventoryComplete: true,
		Review: first, ReviewTotal: len(first)}}
	old := buildPostUpgrade(in)
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if mode == "split only" {
		old.Operator = []string{legacyScope, legacyGap, legacyKey, priorView, priorTable,
			otherNote, `Check "public.z_parent". ` + legacyView}
	} else if mode == "shared key" {
		old.Operator = append(old.Operator, priorTable, otherNote)
	}
	if err := recordUpgradeReview(d.ctx, conn, in, old); err != nil {
		t.Fatal(err)
	}
	if mode == "split only" {
		// Synthetic combination of the positive count and the old wording.
		const mark = `UPDATE sage.findings SET detail=jsonb_set(detail, '{planned_steps}', '1')
            WHERE category='post_upgrade_review' AND detail->>'change'=$1
            AND NOT (detail ? 'pending_review')`
		tag, err := conn.Exec(d.ctx, mark, event.EventID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("stage review without pending work: %v, %v", tag, err)
		}
		return
	}
	writeOverlappingDraft(t, d, conn, in, mode)
}

func writeOverlappingDraft(t *testing.T, d liveDB, conn *pgxpool.Conn,
	in postUpgradeInput, mode string) {
	t.Helper()
	prior, work := storedPartitionAdvice(t, d)
	if !strings.Contains(work, legacyScope+" "+legacyGap+` Check "`) {
		t.Fatalf("missing prior combined summary: %q", work)
	}
	in.Tables, in.Fallback = baseInput().Tables[:1], []int64{99}
	in.Tables[0].NeedsRefresh = true
	in.LiveText.Review = []TextReview{
		{Name: "public.a_child", Kind: "materialized view"},
		{Name: "public.routed", Kind: "partition key"},
		{Name: "public.z_parent", Kind: "materialized view"},
	}
	in.LiveText.ReviewTotal = len(in.LiveText.Review)
	next := buildPostUpgrade(in)
	if mode == "shared view" {
		next.Operator = append(next.Operator, priorTable, otherNote)
	}
	if err := recordUpgradeReview(d.ctx, conn, in, next); err != nil {
		t.Fatal(err)
	}
	requirePendingPartition(t, d, prior)
}

func TestPG19PartitionEmptyExample(t *testing.T) {
	for _, namedFirst := range []bool{true, false} {
		t.Run(strconv.FormatBool(namedFirst), func(t *testing.T) {
			d := currentMajorStore(t)
			seedOptionalReview(t, d, namedFirst)
			var last string
			for i := range 2 {
				out, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
				if err != nil || len(out.Existing)+len(out.Planned) != 0 || postUpgradePlans(t, d) != 0 {
					t.Fatalf("executed interrupted work: %+v %v", out, err)
				}
				short, work := storedPartitionAdvice(t, d)
				for _, body := range []string{short, work} {
					for _, want := range []string{legacyScope, legacyGap, "public.routed", currentRouting} {
						if strings.Count(body, want) != 1 {
							t.Errorf("need one %q after recovery: %s", want, body)
						}
					}
				}
				if strings.Count(work, otherNote) != 1 || i == 1 && work != last {
					t.Errorf("lost earlier note or changed on repeat: %q", work)
				}
				last = work
			}
		})
	}
}

func seedOptionalReview(t *testing.T, d liveDB, namedFirst bool) {
	t.Helper()
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid version event")
	}
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for i, named := range []bool{namedFirst, !namedFirst} {
		re := ReindexSection{Section: Section{State: SectionUnknown}, InventoryComplete: true}
		if named {
			re.ReviewTotal = 1
			re.Review = []TextReview{{Name: "public.routed", Kind: "partition key"}}
		}
		in := postUpgradeInput{Change: event, Database: d.name, LiveText: &re}
		if i == 1 {
			in.Fallback, in.Tables = []int64{99}, baseInput().Tables[:1]
			in.Tables[0].NeedsRefresh = true
		}
		draft := buildPostUpgrade(in)
		if i == 0 {
			draft.Operator = append(draft.Operator, otherNote)
		}
		if err := recordUpgradeReview(d.ctx, conn, in, draft); err != nil {
			t.Fatal(err)
		}
	}
	const pending = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
        AND detail#>>'{pending_review,detail,planned_steps}'='1'
        AND detail->>'work' LIKE '%operator%'`
	if countRows(t, d, pending) != 1 {
		t.Fatal("expected pending work and the previous operator note")
	}
}

// The earlier recovery could leave the warning with and without an example.
// An unrelated operator note must not be treated as a generated comparison.
func TestPG19PartitionMergeRepeatedSummary(t *testing.T) {
	d := currentMajorStore(t)
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid version event")
	}
	in := postUpgradeInput{Change: event, Database: d.name, LiveText: &ReindexSection{
		Section: Section{State: SectionUnknown}, InventoryComplete: true, ReviewTotal: 1,
		Review: []TextReview{{Name: "public.routed", Kind: "partition key"}}}}
	old := buildPostUpgrade(in)
	old.Operator = append([]string{legacyScope + " " + legacyGap}, old.Operator...)
	const note = legacyScope + " " + legacyGap + " " + otherNote
	old.Operator = append(old.Operator, note, priorTable)
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := recordUpgradeReview(d.ctx, conn, in, old); err != nil {
		t.Fatal(err)
	}
	writeOverlappingDraft(t, d, conn, in, "repeated")
	out, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
	if err != nil || len(out.Existing)+len(out.Planned) != 0 || postUpgradePlans(t, d) != 0 {
		t.Fatalf("executed interrupted work: %+v %v", out, err)
	}
	short, work := storedPartitionAdvice(t, d)
	if strings.Count(work, note) != 1 || strings.Count(work, priorTable) != 1 {
		t.Fatalf("lost separate note: %q", work)
	}
	clean := strings.Replace(work, note, "", 1)
	for _, item := range []string{legacyScope, legacyGap, "public.a_child", "public.routed"} {
		if strings.Count(clean, item) != 1 || !strings.Contains(short, item) {
			t.Errorf("repeated or missing %q in %q or %q", item, short, work)
		}
	}
}
