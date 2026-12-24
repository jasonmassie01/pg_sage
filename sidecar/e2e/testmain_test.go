//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The ordinary binary is immutable and shared only within one go test
// process. Every scenario runs a separate child, database and config.
// Variant builds with different tags or CGO settings never use this cache.
var ordinaryBinary struct {
	sync.Mutex
	dir  string
	path string
}

func TestMain(m *testing.M) {
	// cgo-less local builds would queue every unattended mutation.
	executor.AssumeASTValidationForTests()
	code := testdb.Run(m.Run, "e2e")
	if ordinaryBinary.dir != "" {
		if err := os.RemoveAll(ordinaryBinary.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove temporary sidecar build:", err)
			code = 1
		}
	}
	os.Exit(code)
}
