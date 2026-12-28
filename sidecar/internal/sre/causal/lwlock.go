package causal

import (
	"fmt"
	"sort"
	"strings"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// LWLock contention family: lwlock_waits samples of active backends,
// classified by the LWLock they wait on. A class is supported when at
// least lwMinWaiters backends wait on it in at least half of the samples
// over two or more distinct instants. A class absent from a complete series is
// ruled out. Waits on LWLocks no node models are reported, not forced
// into a class.

// LWLock thresholds.
const (
	lwMinWaiters  = 4
	lwMinSamples  = 2
	lwActiveShare = 4 // the peak is at least a quarter of active backends
)

// lwlockClasses maps LWLock event names (PostgreSQL 14 to 19, including
// the older lower-case and *ControlLock names) to their class.
var lwlockClasses = map[string]NodeID{
	"LockManager": LockManagerContention, "lock_manager": LockManagerContention,
	"LockFastPath": LockManagerContention,
	"SubtransSLRU": SubtransSLRUContention, "SubtransBuffer": SubtransSLRUContention,
	"SubtransControlLock":        SubtransSLRUContention,
	"MultiXactOffsetSLRU":        MultiXactSLRUContention,
	"MultiXactOffsetBuffer":      MultiXactSLRUContention,
	"MultiXactMemberSLRU":        MultiXactSLRUContention,
	"MultiXactMemberBuffer":      MultiXactSLRUContention,
	"MultiXactOffsetControlLock": MultiXactSLRUContention,
	"MultiXactMemberControlLock": MultiXactSLRUContention,
	"MultiXactGen":               MultiXactSLRUContention,
	"WALWrite":                   WALWriteContention, "WALInsert": WALWriteContention,
	"WALBufMapping": WALWriteContention, "WALWriteLock": WALWriteContention,
	"BufferMapping": BufferContention, "BufferContent": BufferContention,
	"buffer_mapping": BufferContention, "buffer_content": BufferContention,
}

// LWLockClass returns the class node of an LWLock wait event name.
func LWLockClass(event string) (NodeID, bool) {
	id, ok := lwlockClasses[event]
	return id, ok
}

// ContentionEvent returns the expected wait type and class. PG19 reports
// buffer content locks under Buffer. BufferCleanup is a pin wait and must
// never contribute to a content-lock diagnosis.
func ContentionEvent(name string) (string, NodeID, bool) {
	switch name {
	case "BufferShared", "BufferExclusive", "BufferShareExclusive":
		return "Buffer", BufferContention, true
	}
	id, ok := LWLockClass(name)
	return "LWLock", id, ok
}

var lwlockOrder = []NodeID{LockManagerContention, SubtransSLRUContention,
	MultiXactSLRUContention, WALWriteContention, BufferContention}

// lwSample is one decoded sample.
type lwSample struct {
	ev     string
	active int64
	class  map[NodeID]int64
	events map[string]int64 // LWLocks and PG19 buffer content waits
	query  map[NodeID]map[int64]int64
}

func newLWSample(o Observation, gs []probes.WaitGroup) lwSample {
	s := lwSample{ev: o.EvidenceID, class: map[NodeID]int64{}, events: map[string]int64{},
		query: map[NodeID]map[int64]int64{}}
	for _, g := range gs {
		s.active = max(s.active, g.ActiveBackends)
		typ, id, ok := ContentionEvent(g.Event)
		if g.Type != typ {
			continue
		}
		s.events[g.Event] += g.Backends
		if !ok {
			continue
		}
		s.class[id] += g.Backends
		if g.InCurrentDatabase && g.QueryIDKnown {
			if s.query[id] == nil {
				s.query[id] = map[int64]int64{}
			}
			s.query[id][g.QueryID] += g.Backends
		}
	}
	return s
}

// DiagnoseLWLock requires a complete series of distinct observations before
// scoring or excluding a class. Include usable facts even when the gaps prevent a verdict.
func DiagnoseLWLock(obs []Observation) Diagnosis {
	ser, missing := usableSeries(obs, probes.LWLockWaits)
	var ss []lwSample
	var first, last Observation
	seen := map[string]bool{}
	for _, o := range ser {
		gs, reason := waitReading(o, last, seen)
		if reason != "" {
			missing = append(missing, Missing{ProbeID: probes.LWLockWaits, Reason: reason})
			continue
		}
		if len(ss) == 0 {
			first = o
		}
		last = o
		seen[o.EvidenceID] = true
		ss = append(ss, newLWSample(o, gs))
	}
	if len(ss) > 0 && len(ss) < lwMinSamples {
		missing = append(missing, Missing{ProbeID: probes.LWLockWaits, Reason: "too_few_samples"})
	}
	span := spanSeconds(first, last)
	scored := ss
	if len(missing) > 0 {
		scored = nil
	}
	hs := make([]Hypothesis, 0, len(lwlockOrder))
	for _, id := range lwlockOrder {
		hs = append(hs, scoreLWClass(id, scored, span))
	}
	d := rank(FamilyLWLock, hs)
	d.Missing = missing
	d.Observed = lwObserved(ss)
	return d
}

func waitReading(o, last Observation, seen map[string]bool) ([]probes.WaitGroup, string) {
	switch {
	case o.Result.Truncated:
		return nil, "truncated_sample"
	case o.EvidenceID == "" || o.Result.ObservedAt.IsZero():
		return nil, "unreadable_sample"
	case seen[o.EvidenceID] || o.Result.ObservedAt.Equal(last.Result.ObservedAt):
		return nil, "duplicate_sample"
	}
	gs, err := probes.WaitGroups(o.Result)
	if err != nil {
		return nil, "unreadable_sample"
	}
	return gs, ""
}

// lwTally is one class's waits across the samples.
type lwTally struct {
	total, peak, peakActive, all int64
	hot                          int
	event, peakEv                string
	qid, qidWaits                int64
}

func tallyClass(id NodeID, ss []lwSample) lwTally {
	var t lwTally
	events, queries := map[string]int64{}, map[int64]int64{}
	for _, s := range ss {
		n := s.class[id]
		t.total += n
		for e, c := range s.events {
			t.all += c
			if _, cls, ok := ContentionEvent(e); ok && cls == id {
				events[e] += c
			}
		}
		for q, c := range s.query[id] {
			queries[q] += c
		}
		if n >= lwMinWaiters {
			t.hot++
		}
		if n >= t.peak {
			t.peak, t.peakActive, t.peakEv = n, s.active, s.ev
		}
	}
	t.event, _ = topKey(events)
	t.qid, t.qidWaits = topInt(queries)
	return t
}

func scoreLWClass(id NodeID, ss []lwSample, span float64) Hypothesis {
	h := newHypothesis(id, "Contention waits")
	if len(ss) < lwMinSamples {
		return h
	}
	t := tallyClass(id, ss)
	if t.total == 0 {
		for _, s := range ss {
			h.contradict(s.ev, "no backend waited on this class in this sample")
		}
		return h
	}
	typ, _, _ := ContentionEvent(t.event)
	h.Subject = typ + " " + probes.FormatValue(t.event)
	if t.hot < lwMinSamples || t.hot < (len(ss)+1)/2 {
		return h
	}
	h.add(0.4, t.peakEv, fmt.Sprintf("at least %d backends waited on this class in %d of %d "+
		"samples over %s s (peak %d)", lwMinWaiters, t.hot, len(ss), fv(span), t.peak))
	queryRef := addWaitEvidence(&h, id, ss, t)
	if t.total*2 >= t.all {
		h.add(0.2, t.peakEv, fmt.Sprintf("it accounts for %s%% of the sampled contention waits",
			pct(float64(t.total)/float64(t.all))))
	}
	if t.peakActive > 0 && t.peak*lwActiveShare >= t.peakActive {
		h.add(0.1, t.peakEv, fmt.Sprintf("the peak is %d of %d active backends", t.peak,
			t.peakActive))
	}
	if t.qidWaits > 0 && t.qidWaits*2 >= t.total {
		h.Subject = fmt.Sprintf("queryid %d", t.qid)
		h.add(0.1, queryRef, fmt.Sprintf("queryid %d accounts for %d of the %d sampled waits",
			t.qid, t.qidWaits, t.total))
	}
	return h
}

// Keep the supporting observations visible without adding confidence.
// The aggregate query share cites its largest measured contribution.
func addWaitEvidence(h *Hypothesis, id NodeID, ss []lwSample, t lwTally) string {
	var ref string
	var best int64
	for _, s := range ss {
		n := s.class[id]
		if n == 0 {
			continue
		}
		text := fmt.Sprintf("%d backends waited on this class", n)
		if count := s.events[t.event]; count > 0 {
			text += fmt.Sprintf(", %d on %s", count, h.Subject)
		}
		if count := s.query[id][t.qid]; count > 0 {
			text += fmt.Sprintf(", %d for queryid %d", count, t.qid)
			if count > best {
				best, ref = count, s.ev
			}
		}
		h.add(0, s.ev, text)
	}
	return ref
}

func lwObserved(ss []lwSample) []Fact {
	var facts []Fact
	for _, s := range ss {
		var waiting int64
		for _, c := range s.events {
			waiting += c
		}
		text := fmt.Sprintf("%d active backends, %d waiting for lightweight locks "+
			"or buffer content locks", s.active, waiting)
		if top := topEvents(s.events, 3); top != "" {
			text += ", most waited: " + top
		}
		facts = append(facts, Fact{EvidenceID: s.ev, Text: text})
	}
	return facts
}

func topEvents(events map[string]int64, n int) string {
	type kv struct {
		k string
		v int64
	}
	var all []kv
	for k, v := range events {
		all = append(all, kv{k, v})
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].v > all[j].v || (all[i].v == all[j].v && all[i].k < all[j].k)
	})
	var parts []string
	for i, e := range all {
		if i == n {
			break
		}
		parts = append(parts, fmt.Sprintf("%s (%d)", probes.FormatValue(e.k), e.v))
	}
	return strings.Join(parts, ", ")
}

// topKey is the key with the largest count (ties to the lower key).
func topKey(m map[string]int64) (string, int64) {
	best, bestN := "", int64(-1)
	for k, n := range m {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	return best, bestN
}

// topInt is the integer key with the largest count (ties to the lower).
func topInt(m map[int64]int64) (int64, int64) {
	var best, bestN int64
	found := false
	for k, n := range m {
		if !found || n > bestN || (n == bestN && k < best) {
			best, bestN, found = k, n, true
		}
	}
	return best, bestN
}
