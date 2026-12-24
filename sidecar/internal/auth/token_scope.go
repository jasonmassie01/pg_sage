package auth

import (
	"context"
	"sort"
)

// TokenGrantSource is present only in modes enforcing per-database grants.
type TokenGrantSource interface {
	UserDatabaseGrants(context.Context, int) (map[string]string, error)
}

type tokenGrantKey struct{}

// WithTokenGrants exposes the router's grant store to self-authenticating
// endpoints. The snapshot is taken after authentication, once per request.
func WithTokenGrants(ctx context.Context, src TokenGrantSource) context.Context {
	if src == nil {
		src = NewDatabaseGrantStore(nil)
	}
	return context.WithValue(ctx, tokenGrantKey{}, src)
}

// OwnerTokenScope intersects a person's token with current grants. Reads and
// proposals have different minimum roles. A nil set means no extra restriction,
// a non-nil empty set denies all, and a failed lookup never falls back.
func OwnerTokenScope(ctx context.Context, owner int, role string, dbs []string) (
	[]string, map[string]bool, error) {
	src, enabled := ctx.Value(tokenGrantKey{}).(TokenGrantSource)
	if !enabled || role == RoleAdmin {
		return dbs, nil, nil
	}
	writes := map[string]bool{}
	if owner <= 0 {
		return []string{}, writes, nil
	}
	grants, err := src.UserDatabaseGrants(ctx, owner)
	if err != nil {
		return []string{}, writes, err
	}
	visible, scoped := VisibleDatabases(role, grants)
	if !scoped {
		return dbs, nil, nil
	}
	reads := VisibleTokenDatabases(dbs, visible)
	for _, db := range reads {
		if RoleAtLeast(EffectiveDatabaseRole(role, grants, db), RoleOperator) {
			writes[db] = true
		}
	}
	return reads, writes, nil
}

// VisibleTokenDatabases preserves the distinction between deny-all and unscoped.
func VisibleTokenDatabases(list []string, visible map[string]bool) []string {
	out := []string{}
	if list == nil {
		for db := range visible {
			out = append(out, db)
		}
		sort.Strings(out)
		return out
	}
	for _, db := range list {
		if visible[db] {
			out = append(out, db)
		}
	}
	return out
}
