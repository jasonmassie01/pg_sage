package catalogfacts

import (
	"regexp"
	"slices"
	"strings"
)

// SafeDuplicate allows removal of a stand-alone unique copy only when the
// other copy enforces the very same rule, including its timing.
func SafeDuplicate(keep, drop Index) bool {
	if drop.Pinned() || !SameIndex(keep, drop) {
		return false
	}
	return !drop.Unique || keep.Unique && keep.Deferred == drop.Deferred &&
		keep.NullsNotDistinct == drop.NullsNotDistinct
}

// StrictCover describes a trade-off for the operator. A small partial index
// can outperform a full index even if all of its keys are otherwise covered.
// Never propose a whole-table replacement for such a partial index.
func StrictCover(keep, drop Index) bool {
	if keep.AM != "btree" || drop.Pinned() || drop.Unique || drop.Keys != len(drop.Names) {
		return false
	}
	if len(keep.Names) <= len(drop.Names) && keep.Predicate == drop.Predicate {
		return false
	}
	if keep.Predicate != drop.Predicate {
		if !PredicateCovers(keep.Predicate, drop.Predicate) {
			return false
		}
		drop.Predicate = keep.Predicate
	}
	return Covers(keep, drop)
}

// Compare only a small grammar of complete expressions in the server's own
// pg_get_expr format. No OR, casts, functions, strings, quoted names, nested
// booleans or BETWEEN. Unrecognised expressions get no implication proof.
var simpleTerm = regexp.MustCompile(
	`^\([a-z_][a-z_0-9]* (?:IS (?:NOT )?NULL|(?:<=|>=|=|<>|<|>) -?[0-9]+)\)$`)

func PredicateCovers(keep, drop string) bool {
	if len(drop) > 2048 || len(keep) > 2048 || !simpleTerm.MatchString(keep) ||
		!strings.HasPrefix(drop, "((") || !strings.HasSuffix(drop, "))") {
		return false
	}
	terms := strings.Split(drop[1:len(drop)-1], " AND ")
	if len(terms) < 2 || !slices.Contains(terms, keep) {
		return false
	}
	for _, term := range terms {
		if !simpleTerm.MatchString(term) {
			return false
		}
	}
	return true
}
