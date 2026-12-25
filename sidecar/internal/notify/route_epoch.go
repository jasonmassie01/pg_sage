package notify

import "sync/atomic"

var routeEpoch atomic.Uint64

// RoutesChanged invalidates every cached destination. Until the replacement
// snapshot is read, a deleted destination must never receive another page.
func RoutesChanged() { routeEpoch.Add(1) }
