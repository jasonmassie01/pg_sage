package backendguard

import "fmt"

// WaitingChange explains why a reader in front of a strong relation lock
// should not be cancelled. Zero waiters includes older evidence with no count.
func WaitingChange(change, root, waiters int) string {
	s := fmt.Sprintf("Stop the waiting change first. Process %d waits for process %d", change, root)
	switch waiters {
	case 0:
		return s + "."
	case 1:
		return s + ", and 1 session waits behind it."
	default:
		return fmt.Sprintf("%s, and %d sessions wait behind it.", s, waiters)
	}
}
