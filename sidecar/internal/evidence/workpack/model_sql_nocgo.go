//go:build !cgo

package workpack

// The PostgreSQL scanner is unavailable in this build.
func (ps *pseudonymizer) sqlText(s string) string {
	return ps.replaceNames(s, true)
}
