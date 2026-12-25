// Package catalogfacts compares server facts. Each comparison is local to a table.
package catalogfacts

import (
	"cmp"
	"slices"
	"strings"
)

// Index stores actual key names followed by INCLUDE names. An expression
// has an empty name and is identified by its server-rendered expression.
type Index struct {
	Names                              []string
	Keys                               int
	Options                            []int16
	Classes, Collations                []uint32
	AM, Predicate, Expressions         string
	Protected, Unready                 bool
	ReplicaIdentity, Clustered         bool
	Unique, NullsNotDistinct, Deferred bool
	RelOptions                         []string
}

func (x Index) UsableKeys() []string {
	if x.Keys <= 0 || x.Keys > len(x.Names) || x.Unready {
		return nil
	}
	return x.Names[:x.Keys]
}

func (x Index) Pinned() bool {
	return x.Protected || x.ReplicaIdentity || x.Clustered || x.Unready
}

// Columns alone are not enough. A btree can read the entire key backwards,
// but it cannot flip the direction of just one column of a compound key.
func SameOrder(am string, a, b []int16) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	if slices.Equal(a, b) {
		return true
	}
	if am != "btree" {
		return false
	}
	for i, direction := range a {
		if direction^3 != b[i] {
			return false
		}
	}
	return true
}

func SameIndex(a, b Index) bool {
	return a.Keys == b.Keys && slices.Equal(a.Names, b.Names) && samePrefix(a, b)
}

func samePrefix(a, b Index) bool {
	n := b.Keys
	if n <= 0 || a.Keys < n || len(a.UsableKeys()) < n || len(b.UsableKeys()) < n ||
		len(a.Options) < n || len(b.Options) < n ||
		len(a.Classes) < n || len(b.Classes) < n ||
		len(a.Collations) < n || len(b.Collations) < n {
		return false
	}
	return a.AM == b.AM && a.AM != "" && a.Predicate == b.Predicate &&
		a.Expressions == b.Expressions && slices.Equal(a.RelOptions, b.RelOptions) &&
		slices.Equal(a.Names[:n], b.Names[:n]) &&
		SameOrder(a.AM, a.Options[:n], b.Options[:n]) &&
		slices.Equal(a.Classes[:n], b.Classes[:n]) &&
		slices.Equal(a.Collations[:n], b.Collations[:n])
}

func Covers(wide, narrow Index) bool {
	if narrow.Unique && (!wide.Unique || wide.Keys != narrow.Keys ||
		wide.NullsNotDistinct != narrow.NullsNotDistinct) {
		return false
	}
	if !samePrefix(wide, narrow) {
		return false
	}
	if wide.AM != "btree" {
		return SameIndex(wide, narrow)
	}
	for _, name := range narrow.Names[narrow.Keys:] {
		if name == "" || !slices.Contains(wide.Names, name) {
			return false
		}
	}
	return true
}

func LeadingSet[T comparable](need, have []T) bool {
	if len(need) == 0 || len(have) < len(need) {
		return false
	}
	for i, k := range need {
		if slices.Contains(need[:i], k) || !slices.Contains(have[:len(need)], k) {
			return false
		}
	}
	return true
}

// FKAccessMethod tests the access method only. Callers must also prove
// key coverage, usability and any predicate before trusting the index.
func FKAccessMethod(am string, count int) bool {
	return count > 0 && (am == "btree" || am == "hash" && count == 1)
}

func SupportsFK(am, predicate string, keys, columns []string) bool {
	if !FKAccessMethod(am, len(keys)) {
		return false
	}
	return LeadingSet(columns, keys) && FKPredicate(predicate, columns)
}

// FK lookups cannot match NULL. Only accept a direct server spelling on
// one of the actual FK columns. An unrelated partial index cannot suffice.
func FKPredicate(predicate string, columns []string) bool {
	if predicate == "" {
		return true
	}
	for _, k := range columns {
		quoted := `"` + strings.ReplaceAll(k, `"`, `""`) + `"`
		if matchesNotNull(quoted, predicate) {
			return true
		}
		if bareIdentifier(k) && matchesNotNull(k, predicate) {
			return true
		}
	}
	return false
}

func matchesNotNull(key, predicate string) bool {
	s := key + " IS NOT NULL"
	return predicate == s || predicate == "("+s+")"
}

func bareIdentifier(k string) bool {
	for i, c := range k {
		if c == '_' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return k != ""
}

type Rank struct {
	OID                                                              uint32
	Primary, Protected, Attached, ReplicaIdentity, Unique, Clustered bool
}

func Compare(a, b Rank) int {
	for _, pair := range [][2]bool{
		{a.Primary, b.Primary}, {a.Protected, b.Protected}, {a.Attached, b.Attached},
		{a.ReplicaIdentity, b.ReplicaIdentity}, {a.Unique, b.Unique}, {a.Clustered, b.Clustered},
	} {
		if pair[0] != pair[1] {
			if pair[0] {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(a.OID, b.OID)
}
