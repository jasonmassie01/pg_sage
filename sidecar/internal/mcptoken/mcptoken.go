// Package mcptoken issues, lists, revokes and validates the scoped API
// tokens MCP clients authenticate with (control database, table
// sage.mcp_tokens). Only the SHA-256 of a token is stored; the plaintext
// is returned once, by Create.
//
// Agent tokens can read and propose, never approve. Operator tokens are
// bound to a person (an operator or admin) and carry at most the scopes of
// that person's current role, re-checked on every use.
package mcptoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SecretPrefix starts every plaintext token: SecretPrefix + 43 base64url
// characters (32 random bytes).
const SecretPrefix = "pgs_mcp_"

// Token lifetimes accepted by Create.
const (
	MinLifetime = time.Hour
	MaxLifetime = 90 * 24 * time.Hour
)

const (
	secretBytes   = 32
	secretBodyLen = 43 // base64url of 32 bytes, no padding
	prefixLen     = 12
)

// Kind is who a token is for.
type Kind string

const (
	KindAgent    Kind = "agent"
	KindOperator Kind = "operator"
)

// Scopes, in canonical order. ScopeMetrics authorizes a Prometheus scrape
// of /metrics on the API listener and grants no MCP tool: it is a token's
// only scope, on an operator token (observability-08).
const (
	ScopeRead    = "read"
	ScopePropose = "propose"
	ScopeApprove = "approve"
	ScopeMetrics = "metrics"
)

var (
	ErrInvalid         = errors.New("mcptoken: invalid token request")
	ErrApproveForAgent = errors.New("mcptoken: approve scope is only for operator tokens")
	ErrOwnerRequired   = errors.New(
		"mcptoken: an operator token needs an enabled operator or admin owner")
	// ErrPrincipalRequired: from G1 an agent token is minted for an agent
	// principal (POST /api/v1/agents/{id}/tokens), never on its own.
	ErrPrincipalRequired = errors.New(
		"mcptoken: an agent token is issued for an agent principal")
	ErrNotFound     = errors.New("mcptoken: token not found")
	ErrUnauthorized = errors.New("mcptoken: token invalid, expired or revoked")
	// ErrScopeMissing: the token is valid but lacks the scope the caller
	// needs (ValidateMetrics with a read token, say).
	ErrScopeMissing = errors.New("mcptoken: token lacks the required scope")
)

// CreateRequest describes a token to issue.
type CreateRequest struct {
	Toolsets    []string `json:"toolsets"`
	Name        string
	Kind        Kind
	Scopes      []string
	Databases   []string // ["*"] = every database
	ExpiresIn   time.Duration
	OwnerUserID int // operator tokens only
	// PrincipalID is the agent principal ("agp_…") an agent token acts
	// for; required for agent tokens, refused on operator tokens.
	PrincipalID string
	CreatedBy   string
	// Audit is who issued it; recorded as mcp_token_created (operator) or
	// agent_token_minted (agent) in the insert's transaction.
	Audit Audit
}

// Audit says who made a token change and from where (agentgov-05). The
// sage.auth_audit row it becomes never carries the secret or its hash.
type Audit struct {
	ActorUserID int    // the signed-in admin; 0 when no user made it
	SourceIP    string // the client address as the API resolved it
}

// Token is a stored token. Secret is set only in Create's return value.
type Token struct {
	Toolsets    []string `json:"toolsets"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        Kind     `json:"kind"`
	Scopes      []string `json:"scopes"`
	Databases   []string `json:"databases"` // ["*"] when all
	OwnerUserID *int     `json:"owner_user_id,omitempty"`
	PrincipalID string   `json:"principal_id,omitempty"`
	// PrincipalStatus is the agent principal's status (active, frozen,
	// retired); set only by List, and only on agent tokens.
	PrincipalStatus string     `json:"principal_status,omitempty"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	RevokedAt       *time.Time `json:"revoked_at,omitempty"`
	RevokedBy       string     `json:"revoked_by,omitempty"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
	Prefix          string     `json:"prefix"`
	Secret          string     `json:"token,omitempty"`
}

// Grant is what a validated token may do right now.
type Grant struct {
	Toolsets    []string `json:"toolsets"`
	TokenID     string
	Name        string
	Kind        Kind
	Scopes      []string
	Databases   []string // nil = every database
	OwnerUserID int      // operator tokens only
	OwnerRole   string   // operator tokens only: the owner's current role
	PrincipalID string   // agent tokens only: the principal it acts for
}

// HashSecret is the stored form of a secret: SHA-256, base64url without
// padding.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// LooksLikeToken reports whether s is shaped like an MCP token (has the
// prefix). It does not validate it.
func LooksLikeToken(s string) bool {
	return strings.HasPrefix(s, SecretPrefix)
}

func newSecret() (string, error) {
	buf := make([]byte, secretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("mcptoken: generating secret: %w", err)
	}
	return SecretPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// wellFormedSecret checks the exact shape so malformed input never
// reaches the database.
func wellFormedSecret(secret string) bool {
	if !LooksLikeToken(secret) || len(secret) != len(SecretPrefix)+secretBodyLen {
		return false
	}
	for _, c := range secret[len(SecretPrefix):] {
		if !isBase64URL(c) {
			return false
		}
	}
	return true
}

func isBase64URL(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '-' || c == '_'
}

// roleScopes are the scopes a person's role allows.
func roleScopes(role string) map[string]bool {
	switch role {
	case "admin", "operator":
		return map[string]bool{ScopeRead: true, ScopePropose: true, ScopeApprove: true,
			ScopeMetrics: true}
	case "viewer":
		// metrics is read-level: a viewer already sees these values in
		// the dashboard.
		return map[string]bool{ScopeRead: true, ScopeMetrics: true}
	default:
		return nil
	}
}
