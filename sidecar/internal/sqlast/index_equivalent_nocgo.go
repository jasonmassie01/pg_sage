//go:build !cgo

package sqlast

// IndexEquivalentForAdvice cannot confirm equivalence without a parser.
func IndexEquivalentForAdvice(string, string) bool { return false }
