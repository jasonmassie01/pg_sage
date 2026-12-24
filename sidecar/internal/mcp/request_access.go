package mcp

import "context"

// AccessState applies to the current request. A prior listing never authorizes a read.
type AccessState uint8

const (
	AccessUnavailable AccessState = iota
	AccessAllowed
	AccessHidden
	AccessStopped
)

type AccessCheck func(context.Context, Principal, string) AccessState
type scopeRestrictions struct{}

func (s *Server) WithAccess(check AccessCheck) *Server {
	s.access = check
	return s
}

func accessFailure(state AccessState) *rpcError {
	if state == AccessStopped {
		return failure(codeAgentStopped, "Agent access is stopped. Ask an administrator to resume it.")
	}
	return failure(codeUnavailable, "Cannot confirm agent access. Check the control database.")
}

func (s *Server) accessContext(ctx context.Context) (context.Context, *rpcError) {
	if s.access == nil {
		return ctx, nil
	}
	p, _ := PrincipalFromContext(ctx)
	if state := s.access(ctx, p, ""); state != AccessAllowed {
		return ctx, accessFailure(state)
	}
	if s.directory == nil {
		return ctx, nil
	}
	allowed := []string{}
	limits := make(map[string]AccessState)
	for _, db := range s.directory.Databases() {
		if !p.MayUseDatabase(db.Name) {
			continue
		}
		state := s.access(ctx, p, db.Name)
		if state == AccessAllowed {
			allowed = append(allowed, db.Name)
		} else {
			limits[db.Name] = state
		}
	}
	p.Databases = allowed
	return context.WithValue(WithPrincipal(ctx, p), scopeRestrictions{}, limits), nil
}

func (s *Server) deniedDatabase(ctx context.Context, name string) *rpcError {
	limits, _ := ctx.Value(scopeRestrictions{}).(map[string]AccessState)
	if state, exists := limits[name]; exists {
		if state != AccessHidden {
			return accessFailure(state)
		}
	}
	if limits != nil {
		return s.unknownDatabase(ctx, name)
	}
	return notPermitted(name)
}
