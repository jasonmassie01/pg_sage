// Package reach describes how a user can reach this installation.
package reach

import "os"

// InContainer identifies the bundled image without probing the host.
func InContainer() bool { return os.Getenv("SAGE_IN_CONTAINER") == "1" }
