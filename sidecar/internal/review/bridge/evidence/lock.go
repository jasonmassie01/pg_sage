package evidence

import (
	"slices"
	"strings"

	"github.com/pg-sage/sidecar/internal/optimizer"
)

// LockedIndex records identity and counts only. A new unlocked pilot must independently
// rediscover a safe action, with a fresh revision and its own approval gate.
type LockedIndex struct {
	Target    string         `json:"target"`
	FindingID string         `json:"finding_id"`
	Name      string         `json:"index_name"`
	TableOID  uint32         `json:"table_oid"`
	Held      int            `json:"held"`
	Queued    int            `json:"queued"`
	Keys      []KeyAttribute `json:"key_attributes"`
}

// Matches checks the disclosed target against either a continued refusal or
// an independently parsed and validated recommendation. It cannot grant a plan.
func (l *LockedIndex) Matches(p *Pilot) bool {
	if l == nil || p == nil || !p.AdvisoryOnly || l.TableOID == 0 || l.Target == "" ||
		l.FindingID == "" || l.Name == "" || len(l.Keys) == 0 {
		return false
	}
	if p.BlockedByLock() && p.Proposal == nil {
		x := p.Conflict
		return x != nil && x.Target == l.Target && x.TableOID == l.TableOID &&
			x.FindingID == l.FindingID && x.Name == l.Name && slices.Equal(x.Keys, l.Keys)
	}
	a := p.Proposal
	if p.Status != "proposed" || a == nil || p.Conflict != nil {
		return false
	}
	spec, err := optimizer.ParseIndexDDL(a.SQL)
	if err != nil || !simpleIndex.MatchString(a.SQL) || a.Target != l.Target ||
		a.TableOID != l.TableOID || a.FindingID != l.FindingID || spec.Name != l.Name ||
		spec.TableSchema+"."+spec.TableName != l.Target || !slices.Equal(a.KeyAttributes, l.Keys) {
		return false
	}
	names := strings.Split(spec.Keys, ",")
	if len(names) != len(l.Keys) {
		return false
	}
	for i, name := range names {
		if strings.Trim(strings.TrimSpace(name), `"`) != l.Keys[i].Name {
			return false
		}
	}
	return true
}
