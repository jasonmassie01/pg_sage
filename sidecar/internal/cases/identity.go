package cases

import "github.com/pg-sage/sidecar/internal/card"

// IdentityKeyForFinding is a finding case's identity: database, category,
// object type, object identifier and, when set, rule id.
func IdentityKeyForFinding(f SourceFinding) string {
	return card.FindingID(f.DatabaseName, f.Category, f.ObjectType, f.ObjectIdentifier, f.RuleID)
}
