package specialist

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/mcptoken"
	"github.com/pg-sage/sidecar/internal/policy"
	sreaction "github.com/pg-sage/sidecar/internal/sre/action"
)

// Identity is the caller: one v1.10.0 MCP token, named after the external
// system it belongs to (PagerDuty, Datadog, AWS DevOps Agent).
type Identity struct {
	PrincipalID string
	OwnerUserID int
	OwnerRole   string
	// RequesterActor is the canonical MCP actor for ownership checks.
	RequesterActor string
	writable       map[string]bool
	agent          *agentguard.Identity
	TokenID        string
	Name           string
	Kind           string // "agent" or "operator"
	Scopes         []string
	Databases      []string // nil = every database
	// Transport is http, mcp, pagerduty, webhook, incidentio or
	// azure_monitor; the last two are audited as http (their vendor is the
	// record's external_ref.system) and owe no result post.
	Transport string
}

// IdentityFromGrant is the identity a validated token grants.
func IdentityFromGrant(g mcptoken.Grant, transport string) Identity {
	return Identity{TokenID: g.TokenID, Name: g.Name, Kind: string(g.Kind),
		PrincipalID: g.PrincipalID, OwnerRole: g.OwnerRole, OwnerUserID: g.OwnerUserID,
		Scopes: slices.Clone(g.Scopes), Databases: slices.Clone(g.Databases),
		Transport: transport}
}

// Has reports whether the identity holds scope. Only read and propose
// exist here: approve is never held through the contract.
func (i Identity) Has(scope string) bool {
	if strings.TrimSpace(i.TokenID) == "" || (scope != ScopeRead && scope != ScopePropose) {
		return false
	}
	for _, s := range i.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// MayUse reports whether the identity may name database.
func (i Identity) MayUse(database string) bool {
	if database == "" {
		return false
	}
	if i.Databases == nil {
		return true
	}
	for _, d := range i.Databases {
		if d == database {
			return true
		}
	}
	return false
}

const maxActorBytes = 128

// Actor is the audit name: "agent:<name>:<token id>" for agent tokens,
// "token:<name>:<token id>" for operator tokens.
func (i Identity) Actor() string {
	prefix := "token:"
	if i.Kind == string(mcptoken.KindAgent) {
		prefix = "agent:"
	}
	actor := prefix + slug(i.Name) + ":" + i.TokenID
	if len(actor) > maxActorBytes {
		actor = actor[:maxActorBytes]
	}
	return actor
}

// slug is a lower-case, dash-separated, bounded form of a token name.
func slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "unnamed"
	}
	return out
}

// Authenticator validates a bearer secret into an identity. A bad,
// expired or revoked token is ErrUnauthenticated; any other error is a
// storage failure (503: a client keeps a valid token through an outage).
type Authenticator interface {
	Authenticate(ctx context.Context, secret string) (Identity, error)
}

// TokenAuthenticator authenticates with the MCP token store.
type TokenAuthenticator struct{ store *mcptoken.Store }

// NewTokenAuthenticator wraps the MCP token store.
func NewTokenAuthenticator(store *mcptoken.Store) TokenAuthenticator {
	return TokenAuthenticator{store: store}
}

// Authenticate implements Authenticator.
func (a TokenAuthenticator) Authenticate(ctx context.Context, secret string) (Identity,
	error) {
	if a.store == nil {
		return Identity{}, ErrUnauthenticated
	}
	identity, g, err := agentguard.Authenticate(ctx, agentguard.NewStore(a.store.Pool()),
		a.store, secret)
	if errors.Is(err, mcptoken.ErrUnauthorized) {
		return Identity{}, ErrUnauthenticated
	}
	if err != nil {
		return Identity{}, fmt.Errorf("%w: validating the token: %v", ErrUnavailable, err)
	}
	id := IdentityFromGrant(g, "http")
	if g.Kind == mcptoken.KindAgent {
		id.agent = &identity
		return id, nil
	}
	id.Databases, id.writable, err = auth.OwnerTokenScope(ctx, g.OwnerUserID,
		g.OwnerRole, g.Databases)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: checking database grants: %v", ErrUnavailable, err)
	}
	return id, nil
}

const remediationTool = "specialist_request_remediation"

func (i Identity) bind(ctx context.Context, tool string) context.Context {
	if i.agent == nil {
		return ctx
	}
	ctx = agentguard.WithIdentity(ctx, *i.agent)
	return policy.WithPrincipalRef(ctx, i.agent.PrincipalRef(tool))
}

// A display actor alone carries no authority. Enforce the same request,
// token, sponsor and task binding for HTTP, OAuth and MCP.
func (i Identity) canPropose(ctx context.Context, db string) bool {
	if i.Kind != string(mcptoken.KindAgent) {
		return i.PrincipalID == "" && (i.writable == nil || i.writable[db])
	}
	id, ok := agentguard.IdentityFromContext(ctx)
	if !ok || id.Principal.ID != i.PrincipalID || !id.MayUseDatabase(db) ||
		(id.TokenID != "" && id.TokenID != i.TokenID) {
		return false
	}
	ref, bound := policy.PrincipalRefFromContext(ctx)
	return bound && ref == id.PrincipalRef(remediationTool) &&
		agentguard.ToolAccess(id.Principal, agentguard.ToolPropose).Allowed
}

func (i Identity) withRequester(ctx context.Context) context.Context {
	actor := i.RequesterActor
	if actor == "" {
		actor = i.Actor()
	}
	return sreaction.WithRequester(ctx, actor, i.Transport)
}
