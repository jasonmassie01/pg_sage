//go:build !cgo

package migration

// Keep the unsupported statement in review without inferring its locks.
func reviewDataChanges(*Classification, int) {}
