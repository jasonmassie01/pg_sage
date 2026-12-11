package causal

import (
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// A slow consumer's retained WAL is weighed against the WAL written
// between the two slot samples, read from the WAL position each sample
// carries (replication_slots v3), not against the pg_stat_wal delta,
// which does not bracket the slot samples: on PostgreSQL 14 a backend
// holds its WAL counts until a transaction ends 500 ms after its last
// report, and a reader accepts a statistics file up to 500 ms old, so a
// write can be counted one window late. PGIncidentBench PG14 (CI run
// 48610354057): the causal-graph arm's 50 MiB write was missing from its
// own window and counted in the next arm's instead, which doubled that
// window's threshold, and the next arm concluded write_surge over a
// consumer that confirmed nothing.

// slotObsAt is slotObs read at WAL position pos: replication_slots v3
// puts the position each row's retained bytes were read at on every row.
func slotObsAt(id string, at time.Time, pos float64, ss ...slot) Observation {
	o := slotObs(id, at, ss...)
	for _, r := range o.Result.Rows {
		r["wal_position_bytes"] = pos
	}
	return o
}

// windowCase is two samples 3 s apart: slots read at positions pos1 and
// pos2, and a WAL statistics delta of stats between the WAL samples. The
// lifetime average WAL rate is about 0.12 MiB/s (walReset).
func windowCase(s1, s2 []slot, pos1, pos2, stats float64) []Observation {
	t1 := t0.Add(3 * time.Second)
	return []Observation{
		slotObsAt("E1", t0, pos1, s1...), walObs("E2", t0, 1e12, walReset),
		archObs("E3", t0, archiveOK),
		slotObsAt("E4", t1, pos2, s2...), walObs("E5", t1, 1e12+stats, walReset),
		archObs("E6", t1, archiveOK),
	}
}

const pos0 = 1170 * mib

// A window shaped like the bench's failing one (representative numbers;
// CI does not record them): the consumer confirmed nothing, so the slot
// retained all 52400224 bytes written between its samples, while the
// statistics counted that write and the previous window's (105000000).
func TestWAL_SlowConsumerOverAWriteTheStatisticsCountedLate(t *testing.T) {
	const written = 52400224
	d := DiagnoseWAL(windowCase([]slot{{"bench_slot", true, 3880}},
		[]slot{{"bench_slot", true, 3880 + written}}, pos0, pos0+written, 105000000))
	root := requireStatus(t, d, SlowConsumer, StatusRoot)
	if root.Subject != `slot "bench_slot"` || root.Confidence < SupportThreshold {
		t.Fatalf("slow consumer root = %+v", root)
	}
	requireStatus(t, d, WriteSurge, StatusContributing)
	requireStatus(t, d, InactiveSlot, StatusRuledOut)
}

// The mirror image: the statistics missed the window's write, so only
// the 1 MiB floor stood between a consumer that keeps up and a slow
// consumer. Retaining 2 MiB more of the 50 MiB written is keeping up.
func TestWAL_KeepingUpSlotOverAWriteTheStatisticsMissed(t *testing.T) {
	d := DiagnoseWAL(windowCase([]slot{{"sub", true, 20 * mib}},
		[]slot{{"sub", true, 22 * mib}}, pos0, pos0+50*mib, 0))
	slow := requireStatus(t, d, SlowConsumer, StatusAlternative)
	if slow.Confidence != 0 || len(slow.Support) != 0 {
		t.Fatalf("2 of 50 MiB retained was scored as a slow consumer: %+v", slow)
	}
	if d.Root != nil {
		t.Fatalf("root = %+v, want none", d.Root)
	}
}

// Boundary: the threshold is half the WAL written between the slot
// samples (inclusive) and at least 1 MiB, whatever the statistics say.
func TestWAL_SlowConsumerThresholdIsHalfTheWALBetweenTheSlotSamples(t *testing.T) {
	for _, c := range []struct {
		name                   string
		written, growth, stats float64
		want                   Status
	}{
		{"half of 40 MiB, statistics doubled", 40 * mib, 20 * mib, 80*mib + 1, StatusRoot},
		{"a byte under half", 40 * mib, 20*mib - 1, 40 * mib, StatusAlternative},
		{"half, statistics missed it", 40 * mib, 20 * mib, 0, StatusRoot},
		{"under the 1 MiB floor", 1.5 * mib, 0.75 * mib, 0, StatusAlternative},
		{"at the 1 MiB floor", 1.5 * mib, mib, 0, StatusRoot},
		{"all of a quiet window", 0.5 * mib, 0.5 * mib, 0, StatusAlternative},
	} {
		d := DiagnoseWAL(windowCase([]slot{{"sub", true, 100 * mib}},
			[]slot{{"sub", true, 100*mib + c.growth}}, pos0, pos0+c.written, c.stats))
		slow, got := byNode(d, SlowConsumer)
		if got != c.want {
			t.Errorf("%s: slow consumer %q, want %q", c.name, got, c.want)
		}
		if supported := len(slow.Support) > 0; supported != (c.want == StatusRoot) {
			t.Errorf("%s: growth support %v: %+v", c.name, slow.Support, slow)
		}
	}
}

// Slot samples without a position (replication_slots v2 evidence, a
// standby that has not replayed yet) keep the statistics delta.
func TestWAL_SlotSamplesWithoutAPositionUseTheWALStatistics(t *testing.T) {
	s1, s2 := []slot{{"standby", true, 100 * mib}}, []slot{{"standby", true, 110 * mib}}
	t1 := t0.Add(3 * time.Second)
	for _, c := range []struct {
		name       string
		pos1, pos2 float64
		stats      float64
		want       Status
	}{
		{"v2, 10 of 50 MiB", math.NaN(), math.NaN(), 50 * mib, StatusAlternative},
		{"v2, 10 of 16 MiB", math.NaN(), math.NaN(), 16 * mib, StatusRoot},
		{"first sample v2", math.NaN(), pos0 + 10*mib, 50 * mib, StatusAlternative},
		{"last sample v2", pos0, math.NaN(), 16 * mib, StatusRoot},
		{"position went back", pos0 + 10*mib, pos0, 50 * mib, StatusAlternative},
	} {
		first, last := slotObs("E1", t0, s1...), slotObs("E4", t1, s2...)
		if !math.IsNaN(c.pos1) {
			first = slotObsAt("E1", t0, c.pos1, s1...)
		}
		if !math.IsNaN(c.pos2) {
			last = slotObsAt("E4", t1, c.pos2, s2...)
		}
		d := DiagnoseWAL([]Observation{first, walObs("E2", t0, 1e12, walReset),
			archObs("E3", t0, archiveOK), last, walObs("E5", t1, 1e12+c.stats, walReset),
			archObs("E6", t1, archiveOK)})
		if _, got := byNode(d, SlowConsumer); got != c.want {
			t.Errorf("%s: slow consumer %q, want %q", c.name, got, c.want)
		}
	}
}

// Without positions and without a WAL rate (the WAL probe failed), only
// the 1 MiB floor is left.
func TestWAL_SlotSamplesWithoutPositionOrRateUseTheFloor(t *testing.T) {
	t1 := t0.Add(3 * time.Second)
	for _, c := range []struct {
		growth float64
		want   Status
	}{{10 * mib, StatusRoot}, {mib - 1, StatusAlternative}} {
		d := DiagnoseWAL([]Observation{
			slotObs("E1", t0, slot{"standby", true, 100 * mib}),
			unavailable("E2", probes.WALCheckpoint, probes.StatusError),
			archObs("E3", t0, archiveOK),
			slotObs("E4", t1, slot{"standby", true, 100*mib + c.growth}),
			unavailable("E5", probes.WALCheckpoint, probes.StatusError),
			archObs("E6", t1, archiveOK)})
		if _, got := byNode(d, SlowConsumer); got != c.want {
			t.Errorf("growth %v without a rate: slow consumer %q, want %q", c.growth, got,
				c.want)
		}
	}
}

// A consumer that keeps up is still ruled out by its own samples, and an
// inactive slot is still the root, whatever the positions say.
func TestWAL_PositionsLeaveTheOtherSlotVerdictsAlone(t *testing.T) {
	d := DiagnoseWAL(windowCase([]slot{{"sub", true, 2 * mib}}, []slot{{"sub", true, mib}},
		pos0, pos0+50*mib, 50*mib))
	requireStatus(t, d, SlowConsumer, StatusRuledOut)
	requireStatus(t, d, WriteSurge, StatusRoot)
	d = DiagnoseWAL(windowCase([]slot{{"cdc", false, 200 * mib}},
		[]slot{{"cdc", false, 250 * mib}}, pos0, pos0+50*mib, 105000000))
	requireStatus(t, d, InactiveSlot, StatusRoot)
	requireStatus(t, d, WriteSurge, StatusContributing)
	requireStatus(t, d, SlowConsumer, StatusRuledOut)
}
