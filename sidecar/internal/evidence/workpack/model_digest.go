package workpack

import (
	"regexp"
	"strings"
)

// Family ids (workload/family/<hex>, growth/workload/<hex>) are 12 hex of
// an unkeyed SHA-256 of the command and the real relation names, and a
// plan fingerprint is an unkeyed SHA-256 of the plan's shape with its real
// names: a reader can confirm a guessed name offline. A hashed model tier
// treats their hex as a name: it becomes t_<10 hex> of the keyed HMAC, in
// ids, fields and chart file names alike, and the pseudonym map takes it
// back to the local hex.

var familyRef = regexp.MustCompile(`\b(?:workload/family|growth/workload)/([0-9a-f]{12})\b`)

// kindDigest names a needle the guard refuses in a hashed tier.
const kindDigest = "an unkeyed digest of local names"

// digestNames is every family hex and plan fingerprint hex of the local
// tier.
func digestNames(local map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, tree := range local {
		for _, s := range allStrings(tree) {
			for _, m := range familyRef.FindAllStringSubmatch(s, -1) {
				out[m[1]] = true
			}
		}
	}
	for _, p := range objects(local[filePlans], "plans") {
		fp, _ := p["fingerprint"].(string)
		if _, hex, ok := strings.Cut(fp, ":"); ok && hex != "" {
			out[hex] = true
		}
	}
	return out
}

// union is a new set of a's and b's members.
func union(a, b map[string]bool) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	for _, m := range []map[string]bool{a, b} {
		for n := range m {
			out[n] = true
		}
	}
	return out
}

// addDigestNeedles makes the guard refuse a digest that the pseudonymizer
// missed.
func addDigestNeedles(idx map[string][]needle, digests map[string]bool) {
	for d := range digests {
		if len(d) >= minNeedle && strings.ContainsAny(d, "abcdef") {
			idx[d[:minNeedle]] = append(idx[d[:minNeedle]], needle{d, kindDigest})
		}
	}
}

// fingerprint keeps a plan fingerprint's version prefix and hides its hex.
func (ps *pseudonymizer) fingerprint(s string) string {
	prefix, hex, ok := strings.Cut(s, ":")
	if !ok {
		prefix, hex = "", s
	}
	p, known := ps.lookup(hex)
	if !known {
		p = "?"
	}
	if !ok {
		return p
	}
	return prefix + ":" + p
}

// chartName is a chart file's name with its family hex hidden:
// charts/<hex>.png or charts/<hex>-growth.png.
func (ps *pseudonymizer) chartName(name string) string {
	base, ok := strings.CutPrefix(name, chartDir)
	if !ok || len(base) < 12 {
		return name
	}
	return chartDir + ps.name(base[:12]) + base[12:]
}
