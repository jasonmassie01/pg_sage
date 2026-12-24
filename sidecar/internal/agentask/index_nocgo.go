//go:build !cgo

package agentask

// Never use a text approximation of PostgreSQL grammar.
func Parse(string) (Index, error) {
	return Index{}, invalid("This build cannot validate index SQL. Use a build with the SQL parser.")
}
