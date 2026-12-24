package main

import (
	"errors"
	"os"

	"github.com/pg-sage/sidecar/internal/schema"
)

// An incompatible start serves only the existing public startup page.
// Expose the validated minimum version, never a database error.
func waitOnNewerSchema(err error) {
	var required *schema.RequiresRelease
	if !errors.As(err, &required) {
		return
	}
	startupPage.release.Store(&required.Version)
	logError("startup", "%s", required.Error())
	<-sigCh
	os.Exit(0)
}
