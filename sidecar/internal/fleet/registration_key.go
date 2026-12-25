package fleet

import (
	"crypto/rand"
	"encoding/hex"
)

// RegistrationKey identifies one local publication, independent of database
// names, queue numbers, and timestamps a replacement might inherit. A caller
// must refresh its review after a restart or republication. This opaque value
// is not a credential. Nil and unpublished runtimes return the empty string.
func (inst *DatabaseInstance) RegistrationKey() string {
	if inst == nil {
		return ""
	}
	if key := inst.registrationKey.Load(); key != nil {
		return *key
	}
	return ""
}

// rotateRegistrationKey runs under the manager's publication lock. Concurrent
// readers can retain their original value until the final identity check.
func (inst *DatabaseInstance) rotateRegistrationKey() {
	var raw [32]byte
	rand.Read(raw[:])
	key := hex.EncodeToString(raw[:])
	inst.registrationKey.Store(&key)
}
