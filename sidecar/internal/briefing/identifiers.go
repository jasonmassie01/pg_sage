package briefing

import (
	"regexp"
	"sort"
	"strings"
)

var (
	qualifiedNameRE = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_$]*(?:\.[A-Za-z_][A-Za-z0-9_$]*)+`)
	underscoredRE   = regexp.MustCompile(`[A-Za-z0-9$]*_[A-Za-z0-9_$]*`)
)

// digestNames collects the database, every held-back target object and
// the identifier-shaped words of the change descriptions: qualified names
// with each of their parts, and underscored words. Words shorter than 3
// characters are left out: they would refuse ordinary sentences.
func digestNames(in DigestInput) []string {
	set := map[string]bool{}
	add := func(name string) {
		for _, n := range append([]string{name}, strings.Split(name, ".")...) {
			if n = strings.Trim(n, `"`); len(n) >= 3 {
				set[n] = true
			}
		}
	}
	if in.Database != "" {
		add(in.Database)
	}
	for _, e := range in.HeldBack {
		for _, obj := range e.TargetObjects {
			add(obj)
		}
	}
	for _, r := range in.Outcomes.Rows {
		for _, text := range []string{r.What, r.Why} {
			for _, m := range qualifiedNameRE.FindAllString(text, -1) {
				add(m)
			}
			for _, m := range underscoredRE.FindAllString(text, -1) {
				add(m)
			}
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
