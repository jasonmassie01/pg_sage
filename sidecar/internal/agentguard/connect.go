package agentguard

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/mcptoken"
	"slices"
)

// ConnectRequest exposes fewer options than the administrative identity
// editor. Ownership belongs to the caller. No database role is provisioned.
type ConnectRequest struct {
	Name, CreatedBy     string
	Databases, Toolsets []string
	StageOnly           bool
	Audit               Audit
}

func (s *Store) Connect(ctx context.Context, q ConnectRequest) (Principal, mcptoken.Token, error) {
	var p Principal
	var tok mcptoken.Token
	if len(q.Databases) == 0 || slices.Contains(q.Databases, "*") {
		return p, tok, invalid("choose one or more named databases")
	}
	level := EnvProd
	if q.StageOnly {
		level = EnvStage
	}
	req, err := (CreateRequest{Name: q.Name, CreatedBy: q.CreatedBy, Profile: "readonly-analyst",
		SponsorUserID: &q.Audit.ActorUserID, EnvCeiling: level, Audit: q.Audit}).normalize()
	if err != nil {
		return p, tok, err
	}
	if err = s.ready(); err != nil {
		return p, tok, err
	}
	id, err := NewID()
	if err != nil {
		return p, tok, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := createInTx(ctx, tx, id, req); err != nil {
			return err
		}
		var e error
		tok, e = mcptoken.CreateInTx(ctx, tx, mcptoken.CreateRequest{
			Name: q.Name, PrincipalID: id, Kind: mcptoken.KindAgent, CreatedBy: q.CreatedBy,
			Scopes: []string{mcptoken.ScopeRead, mcptoken.ScopePropose}, Databases: q.Databases,
			Toolsets: q.Toolsets, ExpiresIn: MaxTokenLifetime, Audit: mcptoken.Audit{
				ActorUserID: q.Audit.ActorUserID, SourceIP: q.Audit.SourceIP}})
		if errors.Is(e, mcptoken.ErrInvalid) {
			return invalid("check the key name, tools and database list")
		}
		if e != nil {
			return e
		}
		p, e = scanPrincipal(tx.QueryRow(ctx, `/* pg_sage */ SELECT `+principalColumns+
			principalFrom+` WHERE p.id=$1`, id))
		return e
	})
	if err != nil {
		return Principal{}, mcptoken.Token{}, err
	}
	return p, tok, nil
}
