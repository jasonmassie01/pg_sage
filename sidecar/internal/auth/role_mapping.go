package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
)

// ErrOAuthUnmapped is an SSO user in no mapped group while
// oauth.unmapped_users is deny.
var ErrOAuthUnmapped = errors.New("oauth: user is in no group mapped to a role")

// rolePrivilege orders roles; a higher rank grants more.
var rolePrivilege = map[string]int{RoleViewer: 1, RoleOperator: 2, RoleAdmin: 3}

// RoleMappingConfigured reports whether IdP groups decide roles.
func RoleMappingConfigured(cfg *config.OAuthConfig) bool {
	return cfg != nil && len(cfg.RoleMapping) > 0
}

// ResolveOAuthRole returns the role an SSO login gets. Without a mapping it
// is the default role (viewer when unset). With one, the highest role of
// any matching group wins (exact, case-sensitive match); a user in no
// mapped group is denied or gets the default role per unmapped_users.
func ResolveOAuthRole(cfg *config.OAuthConfig, groups []string) (string, error) {
	fallback := RoleViewer
	if cfg != nil && cfg.DefaultRole != "" {
		fallback = cfg.DefaultRole
	}
	if !IsValidRole(fallback) {
		return "", fmt.Errorf("oauth: invalid default role %q", fallback)
	}
	if !RoleMappingConfigured(cfg) {
		return fallback, nil
	}
	member := make(map[string]bool, len(groups))
	for _, g := range groups {
		member[g] = true
	}
	best := ""
	for _, m := range cfg.RoleMapping {
		if member[m.Group] && rolePrivilege[m.Role] > rolePrivilege[best] {
			best = m.Role
		}
	}
	if best != "" {
		return best, nil
	}
	if cfg.UnmappedUsers == config.UnmappedUsersDefaultRole {
		return fallback, nil
	}
	return "", ErrOAuthUnmapped
}

// SyncOAuthUserRole sets an SSO user's role to the one their groups map
// to. It returns the previous role and whether it changed. The last-admin
// rule still holds: such a demotion fails with ErrLastAdmin.
func SyncOAuthUserRole(
	ctx context.Context, pool *pgxpool.Pool, userID int, role string,
) (string, bool, error) {
	if !IsValidRole(role) {
		return "", false, fmt.Errorf("%w: %q", ErrInvalidRole, role)
	}
	old, err := UserRole(ctx, pool, userID)
	if err != nil {
		return "", false, err
	}
	if old == role {
		return old, false, nil
	}
	if err := UpdateUserRolePreservingAdmin(ctx, pool, userID, role); err != nil {
		return old, false, err
	}
	return old, true, nil
}

// UserRole returns a user's current role.
func UserRole(ctx context.Context, pool *pgxpool.Pool, userID int) (string, error) {
	var role string
	err := pool.QueryRow(ctx,
		"/* pg_sage auth_user_role v1 */ SELECT role FROM sage.users WHERE id = $1",
		userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading role of user %d: %w", userID, err)
	}
	return role, nil
}

// UserIDByEmail returns the id of the user with this email (any case), so
// a failed login can be audited against the account it targeted. An email
// that matches several accounts returns ErrEmailAmbiguous.
func UserIDByEmail(ctx context.Context, pool *pgxpool.Pool, email string) (int, error) {
	ids, err := usersWithEmail(ctx, pool, email)
	switch {
	case err != nil:
		return 0, err
	case len(ids) == 0:
		return 0, ErrUserNotFound
	case len(ids) > 1:
		return 0, fmt.Errorf("%w: user ids %v", ErrEmailAmbiguous, ids)
	}
	return ids[0], nil
}

// Decision applies only when an identity would create a new local user.
type Decision string

const (
	allow   Decision = "allow"
	refuse  Decision = "refuse"
	waiting Decision = "wait"
)

// ErrOAuthNotOnList means a new public identity needs an administrator.
var ErrOAuthNotOnList = errors.New("oauth: new public identity not admitted")

// DecideNewIdentity applies group policy before issuer defaults. Only the
// configured issuer and authenticated identity claims inform this choice.
func DecideNewIdentity(cfg *config.OAuthConfig, id Identity) (Decision, string) {
	if cfg == nil {
		return refuse, ""
	}
	role, err := ResolveOAuthRole(cfg, id.Groups)
	if err != nil {
		return refuse, ""
	}
	if RoleMappingConfigured(cfg) {
		return allow, role
	}
	if listsConfigured(cfg) {
		if admitted(cfg, id) {
			return allow, role
		}
		return refuse, ""
	}
	if PublicIssuerWithoutMapping(cfg) || publicIssuer(id.Issuer) {
		if id.EmailVerified && id.Email != "" && id.Subject != "" && id.Issuer != "" {
			return waiting, ""
		}
		return refuse, ""
	}
	return allow, role
}

// PublicIssuerWithoutMapping supports one startup warning, independent of
// whether the remote provider is ready for sign-in yet.
func PublicIssuerWithoutMapping(cfg *config.OAuthConfig) bool {
	if cfg == nil || RoleMappingConfigured(cfg) || listsConfigured(cfg) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "google", "github":
		return true
	}
	return publicIssuer(cfg.IssuerURL)
}

func publicIssuer(issuer string) bool {
	issuer = strings.TrimSpace(issuer)
	if issuer == "" {
		return false
	}
	if !strings.Contains(issuer, "://") {
		issuer = "https://" + issuer
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Hostname() == "" {
		return true
	}
	switch strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") {
	case "accounts.google.com", "github.com", "gitlab.com":
		return true
	case "login.microsoftonline.com":
		tenant, _, _ := strings.Cut(strings.TrimLeft(strings.ToLower(u.Path), "/"), "/")
		switch tenant {
		case "common", "organizations", "consumers":
			return true
		}
	}
	return false
}
