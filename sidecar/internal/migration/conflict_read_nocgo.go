//go:build !cgo

package migration

// Keep the unsupported statement in review without inferring its locks.
func reviewConflictReads(*Classification, int) {}
