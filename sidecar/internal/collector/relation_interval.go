package collector

import (
	"math"
	"time"
)

// Keep two starts, never an earlier snapshot. Once the newer start covers
// an hour, it replaces the older one. Cumulative fields stay untouched.
type relationWindow struct {
	start, next     relationStart
	elapsed         time.Duration
	entries         int64
	indexes         int
	broken, changed bool
}

type relationStart struct {
	at                                            time.Time
	inserts, updates, hot, deletes                int64
	seqScans, idxScans, seqRead, fetched, entries int64
}

func (t TableStats) sample(at time.Time) relationStart {
	return relationStart{at, t.NTupIns, t.NTupUpd, t.NTupHotUpd, t.NTupDel,
		t.SeqScan, t.IdxScan, t.SeqTupRead, t.IdxTupFetch, t.window.entries}
}

// Activity returns a copy with interval counters, corresponding index entries
// and elapsed time. A legacy snapshot has display totals only and cannot price
// writes. A broken live observation has neither an interval nor a write rate.
func (t TableStats) Activity(entries float64) (TableStats, float64, time.Duration) {
	w := t.window
	if w == nil {
		return t, entries, 0
	}
	if w.elapsed <= 0 {
		return TableStats{}, 0, 0
	}
	b := w.start
	t.NTupIns -= b.inserts
	t.NTupUpd -= b.updates
	t.NTupHotUpd -= b.hot
	t.NTupDel -= b.deletes
	t.SeqScan -= b.seqScans
	t.IdxScan -= b.idxScans
	t.SeqTupRead -= b.seqRead
	t.IdxTupFetch -= b.fetched
	t.window = nil
	return t, float64(w.entries - b.entries), w.elapsed
}

// ObserveRelations runs before publication. A reset during collection can
// leave newer index and database readings beside old heap counts. Never use
// that mixed snapshot as either endpoint, even if counters have regrown.
func (s *Snapshot) ObserveRelations(prev *Snapshot) {
	if s == nil || len(s.Tables) == 0 {
		return
	}
	windows := make([]relationWindow, len(s.Tables))
	for i := range s.Tables {
		s.Tables[i].window = &windows[i]
	}
	epoch := s.System.RelationStatsEpoch
	if !s.Available("tables") || !s.Available("indexes") || !s.Available("system") ||
		epoch.IsZero() || epoch.After(s.CollectedAt) {
		return
	}
	if prev == nil || !s.CollectedAt.After(prev.CollectedAt) ||
		!epoch.Equal(prev.System.RelationStatsEpoch) || s.System.IsReplica != prev.System.IsReplica {
		prev = nil
	}
	byName := make(map[[2]string]*relationWindow, len(s.Tables))
	byID := make(map[uint32]*TableStats, len(s.Tables))
	for i := range s.Tables {
		t := &s.Tables[i]
		key := [2]string{t.SchemaName, t.RelName}
		if byName[key] != nil || byID[t.RelID] != nil {
			return // the catalog yielded two versions of an object
		}
		byName[key], byID[t.RelID] = t.window, t
	}
	if !s.observeIndexes(prev, byName) {
		return
	}
	if prev != nil {
		for i := range prev.Tables {
			old := &prev.Tables[i]
			if t := byID[old.RelID]; t != nil {
				t.window.resume(t, old, s.CollectedAt)
			}
		}
	}
	for i := range s.Tables {
		t := &s.Tables[i]
		t.window.advance(t, s.CollectedAt)
	}
}

func (s *Snapshot) observeIndexes(prev *Snapshot, windows map[[2]string]*relationWindow) bool {
	prior := make(map[uint32]*IndexStats, len(s.Indexes))
	if prev != nil {
		for i := range prev.Indexes {
			old := &prev.Indexes[i]
			prior[old.IndexRelID] = old
		}
	}
	for i := range s.Indexes {
		idx := &s.Indexes[i]
		id := idx.IndexRelID
		old, known := prior[id]
		if known && old == nil {
			return false // ambiguous ownership, including the first apparent owner
		}
		prior[id] = nil
		w := windows[[2]string{idx.SchemaName, idx.RelName}]
		if w == nil {
			continue
		}
		if id == 0 || !idx.IsValid || idx.IdxScan < 0 ||
			idx.IdxTupFetch < 0 || idx.IdxTupRead < idx.IdxTupFetch ||
			idx.IdxTupRead > math.MaxInt64-w.entries {
			w.broken = true
			continue
		}
		w.indexes++
		w.entries += idx.IdxTupRead
		if old == nil || old.SchemaName != idx.SchemaName || old.RelName != idx.RelName ||
			old.IndexRelName != idx.IndexRelName || old.IndexDef != idx.IndexDef ||
			idx.IdxScan < old.IdxScan || idx.IdxTupRead < old.IdxTupRead ||
			idx.IdxTupFetch < old.IdxTupFetch {
			w.changed = true
		}
	}
	return true
}

func sameReset(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// Compare with the last reading too. Growth since the start can hide a
// regression in the middle of the interval.
func (w *relationWindow) resume(t, old *TableStats, at time.Time) {
	p := old.window
	if w.changed || p == nil || p.start.at.IsZero() || p.indexes != w.indexes ||
		t.SchemaName != old.SchemaName || t.RelName != old.RelName ||
		!sameReset(t.StatsReset, old.StatsReset) ||
		!sameReset(t.IndexStatsReset, old.IndexStatsReset) ||
		t.NTupIns < old.NTupIns || t.NTupUpd < old.NTupUpd || t.NTupDel < old.NTupDel ||
		t.NTupHotUpd < old.NTupHotUpd || t.NTupHotUpd-old.NTupHotUpd > t.NTupUpd-old.NTupUpd ||
		t.SeqScan < old.SeqScan || t.SeqTupRead < old.SeqTupRead ||
		t.IdxScan < old.IdxScan || t.IdxTupFetch < old.IdxTupFetch {
		return
	}
	w.start, w.next = p.start, p.next
	if !w.next.at.IsZero() && at.Sub(w.next.at) >= time.Hour {
		w.start, w.next = w.next, relationStart{}
	}
}

func (w *relationWindow) advance(t *TableStats, at time.Time) {
	if w.broken || t.RelID == 0 || t.Restricted ||
		t.NTupIns < 0 || t.NTupHotUpd < 0 || t.NTupUpd < t.NTupHotUpd || t.NTupDel < 0 ||
		t.SeqScan < 0 || t.SeqTupRead < 0 || t.IdxScan < 0 || t.IdxTupFetch < 0 ||
		(t.IdxScan > 0 || t.IdxTupFetch > 0) && w.indexes == 0 ||
		t.StatsReset != nil && t.StatsReset.After(at) ||
		t.IndexStatsReset != nil && t.IndexStatsReset.After(at) {
		*w = relationWindow{}
		return
	}
	if w.start.at.IsZero() {
		w.start = t.sample(at)
	}
	w.elapsed = at.Sub(w.start.at)
	if w.elapsed >= time.Hour && w.next.at.IsZero() {
		w.next = t.sample(at)
	}
}
