//go:build !cgo

package validation

// Parse cannot bind a proposal without the PostgreSQL parser.
func Parse(string) (Target, bool) { return Target{}, false }
