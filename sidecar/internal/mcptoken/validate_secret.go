package mcptoken

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Validate authenticates secret. Anything wrong with it (malformed,
// unknown, revoked, expired, owner gone or deactivated) is ErrUnauthorized; a storage
// failure is a different, wrapped error. An operator token's scopes are
// narrowed to the owner's current role. last_used_at is recorded at most
// once a minute per token. An agent token authenticates only while it is
// bound to a principal that is not retired; a legacy agent token without
// one fails closed until the G1 migration binds it. A metrics token is a
// scrape credential, never an MCP one: Validate refuses it.
func (s *Store) Validate(ctx context.Context, secret string) (Grant, error) {
	g, err := s.validate(ctx, secret)
	if err != nil {
		return Grant{}, err
	}
	if slices.Contains(g.Scopes, ScopeMetrics) {
		return Grant{}, ErrUnauthorized
	}
	return g, nil
}

// ValidateMetrics authenticates a scrape of /metrics: secret must be a
// valid token holding the metrics scope (ErrUnauthorized otherwise, or
// ErrScopeMissing for a valid token without it).
func (s *Store) ValidateMetrics(ctx context.Context, secret string) (Grant, error) {
	g, err := s.validate(ctx, secret)
	if err != nil {
		return Grant{}, err
	}
	if !slices.Contains(g.Scopes, ScopeMetrics) {
		return Grant{}, ErrScopeMissing
	}
	return g, nil
}

func (s *Store) validate(ctx context.Context, secret string) (Grant, error) {
	if !wellFormedSecret(secret) {
		return Grant{}, ErrUnauthorized
	}
	if err := s.ready(); err != nil {
		return Grant{}, err
	}
	var g Grant
	var kind string
	var owner *int
	var role *string
	err := s.pool.QueryRow(ctx, `/* pg_sage */
		WITH hit AS (
			SELECT t.id, t.name, t.kind, t.scopes, t.databases, t.owner_user_id,
				t.toolsets, t.last_used_at, u.role, COALESCE(t.principal_id, '') AS principal_id
			FROM sage.mcp_tokens t
			LEFT JOIN sage.users u ON u.id = t.owner_user_id AND u.disabled_at IS NULL
			LEFT JOIN sage.guard_principals p ON p.id = t.principal_id
			WHERE t.token_hash = $1 AND t.revoked_at IS NULL AND t.expires_at > now()
			  AND (t.kind <> 'agent' OR p.status IN ('active', 'frozen'))
		), touched AS (
			UPDATE sage.mcp_tokens t SET last_used_at = now()
			FROM hit
			WHERE t.id = hit.id AND (hit.last_used_at IS NULL
				OR hit.last_used_at < now() - interval '1 minute')
		)
		SELECT id::text, name, kind, scopes, databases, owner_user_id, role, principal_id,toolsets
		FROM hit`,
		HashSecret(secret)).Scan(&g.TokenID, &g.Name, &kind, &g.Scopes, &g.Databases,
		&owner, &role, &g.PrincipalID, &g.Toolsets)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, ErrUnauthorized
	}
	if err != nil {
		return Grant{}, fmt.Errorf("mcptoken: validating token: %w", err)
	}
	g.Kind = Kind(kind)
	if len(g.Databases) == 1 && g.Databases[0] == allDatabases {
		g.Databases = nil
	}
	if g.Kind == KindAgent {
		return g, nil
	}
	return narrowToOwner(g, owner, role)
}

// narrowToOwner limits an operator token to its owner's current role.
func narrowToOwner(g Grant, owner *int, role *string) (Grant, error) {
	if owner == nil || role == nil {
		return Grant{}, ErrUnauthorized
	}
	allowed := roleScopes(*role)
	scopes := make([]string, 0, len(g.Scopes))
	for _, s := range g.Scopes {
		if allowed[s] {
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		return Grant{}, ErrUnauthorized
	}
	g.Scopes, g.OwnerUserID, g.OwnerRole = scopes, *owner, *role
	return g, nil
}
