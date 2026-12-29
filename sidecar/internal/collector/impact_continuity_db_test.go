package collector

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Read the durable contract, not the private live window. The record
// belongs to this publication and remains small under catalog churn.
type continuityRecord struct {
	At      time.Time            `json:"at"`
	Reset   time.Time            `json:"reset"`
	Changed map[uint32]time.Time `json:"changed"`
}

func checkContinuity(t *testing.T, s *Snapshot) continuityRecord {
	t.Helper()
	doc, err := json.Marshal(s.System)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Mark json.RawMessage `json:"relation_continuity"`
	}
	if err := json.Unmarshal(doc, &payload); err != nil ||
		len(payload.Mark) == 0 || len(payload.Mark) > 4096 {
		t.Fatalf("need 1 to 4096 bytes of continuity evidence, got %d: %v", len(payload.Mark), err)
	}
	var mark continuityRecord
	if err := json.Unmarshal(payload.Mark, &mark); err != nil ||
		mark.At.UnixMicro() != s.CollectedAt.UnixMicro() {
		t.Fatalf("invalid receipt: %s at %v, %v", payload.Mark, s.CollectedAt, err)
	}
	return mark
}

// The earlier system summary is the only stored evidence. There are no
// previous raw catalog rows to reconstruct or reread on restart.
func TestImpactIntervalContinuityRestart(t *testing.T) {
	p := histfixture.NewPair(t)
	ctx := t.Context()
	if _, err := p.Monitored.Exec(ctx, `CREATE TABLE public.receipt_p (id int)
		PARTITION BY RANGE (id);
		CREATE TABLE public.receipt_a PARTITION OF public.receipt_p
			FOR VALUES FROM (0) TO (100);
		CREATE TABLE public.receipt_b (id int)`); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := p.Monitored.QueryRow(ctx, "SELECT 'public.receipt_p'::regclass::oid").
		Scan(&oid); err != nil || oid == 0 {
		t.Fatalf("parent OID: %d, %v", oid, err)
	}
	version := serverVersion(t, p.Monitored)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		fresh := func() *Collector { return New(p.Monitored, testConfig(), version, noopLog) }
		old := interruptedParent(t, fresh(), oid)
		p.Noise(t, time.Now().UTC())
		restart := checkContinuity(t, collectAndPublish(t, fresh()))
		if !restart.Changed[oid].Equal(old.Changed[oid]) || !restart.Reset.Equal(old.Reset) {
			t.Fatalf("%s lost group interruption: before %+v, restarted %+v", mode, old, restart)
		}
		tag, err := histstore.Resolve(p.Monitored).Exec(ctx, `UPDATE sage.snapshots s
			SET data=data-'relation_continuity' WHERE {db:s} AND s.category='system'`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove legacy marker: %v, %v", tag, err)
		}
		legacy := checkContinuity(t, collectAndPublish(t, fresh()))
		if !legacy.Reset.After(old.At) {
			t.Errorf("%s unmarked predecessor supplied continuity: %+v", mode, legacy)
		}
	}
}

func interruptedParent(t *testing.T, c *Collector, oid uint32) continuityRecord {
	t.Helper()
	ctx := t.Context()
	prior := collectAndPublish(t, c)
	if _, err := c.pool.Exec(ctx, `ALTER TABLE public.receipt_p
		ATTACH PARTITION public.receipt_b FOR VALUES FROM (100) TO (200)`); err != nil {
		t.Fatal(err)
	}
	joined := collectAndPublish(t, c)
	if _, err := c.pool.Exec(ctx,
		"ALTER TABLE public.receipt_p DETACH PARTITION public.receipt_b"); err != nil {
		t.Fatal(err)
	}
	left := collectAndPublish(t, c)
	if len(prior.Partitions) != 1 || len(joined.Partitions) != 2 || len(left.Partitions) != 1 {
		t.Fatal("partition round trip was not observed")
	}
	mark := checkContinuity(t, left)
	if !mark.Changed[oid].After(joined.CollectedAt) ||
		!checkContinuity(t, prior).Changed[oid].IsZero() {
		t.Fatalf("missing interruption or mutated prior publication: %+v", mark)
	}
	doc, err := json.Marshal(left.System)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := histstore.Resolve(c.pool).Exec(ctx, `INSERT INTO sage.snapshots
		(collected_at,category,data{dbcol}) VALUES ($1,'system',$2::jsonb{dbval})`,
		left.CollectedAt, doc)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("persist one system summary: %v, %v", tag, err)
	}
	return mark
}

func TestImpactIntervalContinuityBounds(t *testing.T) {
	t.Parallel()
	epoch := time.Unix(1, 0)
	makeSample := func(hours, inserts int64) *Snapshot {
		s := &Snapshot{CollectedAt: time.Unix(hours*3600, 0).UTC(),
			System: SystemStats{RelationStatsEpoch: epoch}}
		for i := range 4096 {
			s.Tables = append(s.Tables, TableStats{SchemaName: "app",
				RelName: "t_" + strconv.Itoa(i), RelID: uint32(i + 1), NTupIns: inserts})
		}
		return s
	}
	base, churn := makeSample(1, 9000), makeSample(2, 1)
	base.ObserveRelations(nil)
	churn.ObserveRelations(base)
	mark := checkContinuity(t, churn)
	if !mark.Reset.After(base.CollectedAt) {
		t.Fatalf("a bounded record cannot silently forget interrupted objects: %+v", mark)
	}
	missing := makeSample(3, 10000)
	missing.Unavailable = map[string]string{"partitions": "missing"}
	missing.ObserveRelations(churn)
	again := makeSample(4, 11000)
	again.ObserveRelations(missing)
	if got := checkContinuity(t, again); got.Reset.Before(missing.CollectedAt) {
		t.Fatalf("lost the unobserved group interval: %+v", got)
	}
}
