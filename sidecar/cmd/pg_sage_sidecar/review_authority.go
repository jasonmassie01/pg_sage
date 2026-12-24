package main

import "github.com/pg-sage/sidecar/internal/changeplan"

// The first registered fleet runtime owns the API's control pool. A meta
// member receives the meta pool. Neither may substitute the target database
// for a missing credential store. Standalone uses its own authentication DB.
// Database grant enforcement matches the API's restart-bound setting.
func (rt *databaseRuntime) reviewAuthority() changeplan.ReviewAuthority {
	if rt == nil || rt.cfg == nil {
		return changeplan.ReviewAuthority{}
	}
	c := rt.cfg
	meta := c.Mode == "meta" || c.HasMetaDB()
	multi := meta || c.Mode == "fleet"
	control := rt.spec.ControlPool
	if !multi {
		control = rt.spec.Pool
	}
	if meta && control == rt.spec.Pool {
		control = nil
	}
	return changeplan.ReviewAuthority{Control: control, DatabaseGrants: multi && c.API.DatabaseGrants}
}
