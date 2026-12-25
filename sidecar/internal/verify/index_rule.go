package verify

import "math"

const FirstYesHours, FinalLookHours = 2, 72 // no yes before, and always an end
const (
	RoleBeneficiary, RoleWrite, RoleRead     = "beneficiary", "write", "read"
	PurposeSpeed                             = "speed"
	PurposeStatistics                        = "statistics"
	DoWait, DoKeep, DoUndo                   = "wait", "keep", "undo"
	ReasonInvalid, ReasonHurt, ReasonHelped  = "invalid_index", "hurt", "helped"
	ReasonChecking, ReasonNotUsed            = "checking", "not_used"
	ReasonNoClearEffect, ReasonNotMeasurable = "no_clear_effect", "not_measurable"
)

type IndexSample struct {
	Calls         int64
	MeanMs, SEMs  float64 // call-weighted mean and its standard error (Measurement.StdErr)
	BlocksPerCall float64 // shared blocks hit and read
	Buckets       int     // time buckets with calls
}
type IndexStmt struct {
	QueryID       int64
	Role          string
	UsesIndex     bool // its plan names the new index
	Before, After IndexSample
}
type IndexLook struct {
	Hours             float64 // covered hours of each window
	Age               float64 // hours since ReadyAt
	FullDay, Valid    bool
	Scans             int64 // of the new index since ReadyAt; -1 = unknown
	ReplicaUseUnknown bool
	Purpose           string
	Stmts             []IndexStmt
}
type IndexDecision struct {
	Do, Reason               string
	SavedMs, WriteMs, LostMs float64 // S, W, G: milliseconds an hour
	GainPct, HalfWidth       float64
	Used                     bool
}
type sums struct {
	calls                          int64 // of all beneficiaries, after
	beneficiaries, unseen, buckets int
	baseMs, variance               float64
	blocksBefore, blocksAfter      float64
}

// DecideIndex is the only judge of a new index.
func DecideIndex(l IndexLook) IndexDecision {
	if !l.Valid {
		return IndexDecision{Do: DoUndo, Reason: ReasonInvalid}
	}
	if !finiteNonNeg(l.Age) || !finiteNonNeg(l.Hours) || l.Hours == 0 {
		return IndexDecision{Do: DoKeep, Reason: ReasonNotMeasurable}
	}
	d, s := weigh(l)
	d.HalfWidth = TCritical(float64(s.buckets-1), l.alpha()) * math.Sqrt(s.variance)
	if d.Net()+d.HalfWidth < 0 && l.hurts(-d.Net(), s) {
		return d.with(DoUndo, ReasonHurt)
	}
	if s.beneficiaries > 0 && d.Used && d.Net()-d.HalfWidth > 0 && l.clear(d.GainPct, s) {
		return d.with(DoKeep, ReasonHelped)
	}
	return l.withoutProof(d, s)
}

// weigh sums what the index saves (S), costs on writes (W) and takes from other reads (G).
func weigh(l IndexLook) (IndexDecision, sums) {
	var d IndexDecision
	s := sums{buckets: math.MaxInt}
	inPlan := false
	for _, st := range l.Stmts {
		if st.Role == RoleBeneficiary {
			s.calls += st.After.Calls
			inPlan = inPlan || st.UsesIndex
		}
		if !st.measured() {
			if st.Role == RoleBeneficiary && st.Before.Calls+st.After.Calls > 0 {
				s.unseen++
			}
			continue
		}
		perHour := float64(st.After.Calls) / l.Hours
		delta := perHour * (st.After.MeanMs - st.Before.MeanMs) // above 0: slower
		moreBlocks := st.After.BlocksPerCall > 0 &&
			st.After.BlocksPerCall >= 1.15*st.Before.BlocksPerCall
		switch st.Role {
		case RoleBeneficiary:
			s.beneficiaries++
			s.baseMs += perHour * st.Before.MeanMs
			s.blocksBefore += perHour * st.Before.BlocksPerCall
			s.blocksAfter += perHour * st.After.BlocksPerCall
			if delta > 0 && !moreBlocks {
				delta = 0 // slower without more work: load, not the index
			}
			d.SavedMs -= delta
		case RoleWrite:
			if delta <= 0 || st.After.BlocksPerCall <= st.Before.BlocksPerCall {
				continue
			}
			d.WriteMs += delta
		default: // another read: only the index can be blamed, or nobody
			worse := st.UsesIndex && st.After.MeanMs >= 1.15*st.Before.MeanMs
			if delta <= 0 || !moreBlocks && !worse {
				continue
			}
			d.LostMs += delta
		}
		s.addVariance(st, perHour)
	}
	if s.baseMs > 0 {
		d.GainPct = 100 * d.SavedMs / s.baseMs
	}
	d.Used = l.used(inPlan, s.calls)
	return d, s
}

func (d IndexDecision) Net() float64 { return d.SavedMs - d.WriteMs - d.LostMs }
func (d IndexDecision) with(action, reason string) IndexDecision {
	d.Do, d.Reason = action, reason
	return d
}
func (s IndexStmt) measured() bool {
	n := int64(30)
	if s.Role == RoleRead {
		n = 5
	} else if s.Role != RoleWrite && s.Role != RoleBeneficiary {
		return false
	}
	for _, x := range []IndexSample{s.Before, s.After} {
		if x.Calls < n || x.Buckets < 3 || !finiteNonNeg(x.MeanMs) || !finiteNonNeg(x.SEMs) ||
			!finiteNonNeg(x.BlocksPerCall) {
			return false
		}
	}
	return true
}
func (l IndexLook) used(inPlan bool, calls int64) bool {
	if l.Scans < 0 {
		return inPlan
	}
	return l.Scans >= 10 && (inPlan || float64(l.Scans) >= .2*float64(calls))
}
func (l IndexLook) alpha() float64 {
	if l.FullDay {
		return .05
	}
	return .01
}
func (l IndexLook) hurts(loss float64, s sums) bool {
	return loss >= 36000 || l.FullDay && loss >= 3600 && s.beneficiaries > 0 && s.unseen == 0 &&
		l.Purpose != PurposeForeignKey
}
func (l IndexLook) clear(gain float64, s sums) bool {
	if l.Age < FirstYesHours {
		return false
	}
	if !l.FullDay {
		return gain >= 50
	}
	return gain >= 30 || gain >= 10 && s.blocksBefore > 0 && s.blocksAfter <= .9*s.blocksBefore
}
func (l IndexLook) withoutProof(d IndexDecision, s sums) IndexDecision {
	switch {
	case l.Age < FinalLookHours:
		return d.with(DoWait, ReasonChecking)
	case !d.Used && s.calls >= 30 && l.Scans >= 0 && !l.ReplicaUseUnknown && l.Purpose != PurposeForeignKey:
		return d.with(DoUndo, ReasonNotUsed)
	case d.Used && s.beneficiaries > 0:
		return d.with(DoKeep, ReasonNoClearEffect)
	default:
		return d.with(DoKeep, ReasonNotMeasurable)
	}
}

func (s *sums) addVariance(st IndexStmt, perHour float64) {
	s.variance += perHour * perHour *
		(st.Before.SEMs*st.Before.SEMs + st.After.SEMs*st.After.SEMs)
	s.buckets = min(s.buckets, st.Before.Buckets, st.After.Buckets)
}
