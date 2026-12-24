package mcptoken

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

func normalizeToolsets(sets []string) ([]string, error) {
	if !slices.Contains(sets, "core") {
		return nil, invalid("include core in toolsets")
	}
	var out []string
	for _, set := range []string{"core", "dba", "incidents", "ask"} {
		if slices.Contains(sets, set) {
			out = append(out, set)
		}
	}
	if len(sets) != len(out) {
		return nil, invalid("choose each of core, dba, incidents and ask at most once")
	}
	return out, nil
}

// SetToolsets changes the tools on a live key. Permissions, owner and database
// boundaries are independent and unchanged. Concurrent changes serialize in UPDATE.
func (s *Store) SetToolsets(ctx context.Context, id string, sets []string, a Audit) (Token, error) {
	if !uuidPattern.MatchString(id) {
		return Token{}, invalid("invalid token id")
	}
	sets, err := normalizeToolsets(sets)
	if err != nil {
		return Token{}, err
	}
	if err = s.ready(); err != nil {
		return Token{}, err
	}
	var tok Token
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `/* pg_sage mcp_toolsets */
 UPDATE sage.mcp_tokens SET toolsets=$2::text[]
 WHERE id=$1::uuid AND revoked_at IS NULL AND expires_at>now()
 RETURNING `+tokenColumns, id, sets)
		updated, e := scanToken(row)
		if errors.Is(e, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if e != nil {
			return fmt.Errorf("updating token toolsets: %w", e)
		}
		tok = updated
		return recordToken(ctx, tx, a, "mcp_toolsets_changed", tok)
	})
	if err != nil {
		return Token{}, err
	}
	return tok, nil
}
