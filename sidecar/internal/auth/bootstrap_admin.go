package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errBootstrapOccupied = errors.New("admin bootstrap rejected: users already exist")

// BootstrapAdmin creates the first admin, from an operator-supplied secret,
// if no users exist. The operator chose the password, so it is not forced
// to change.
func BootstrapAdmin(
	ctx context.Context, pool *pgxpool.Pool,
	email, password string,
) error {
	return bootstrapAdmin(ctx, pool, email, password, false)
}

// BootstrapGeneratedAdmin creates the first admin with a password pg_sage
// generated and printed; the first sign-in must replace it (apiauth-03).
func BootstrapGeneratedAdmin(
	ctx context.Context, pool *pgxpool.Pool,
	email, password string,
) error {
	return bootstrapAdmin(ctx, pool, email, password, true)
}

func bootstrapAdmin(
	ctx context.Context, pool *pgxpool.Pool,
	email, password string, mustChange bool,
) error {
	const wait = 10 * time.Second
	read, done := context.WithTimeout(ctx, wait)
	count, err := UserCount(read, pool)
	done()
	if err != nil {
		return err
	}
	if count > 0 {
		return errBootstrapOccupied
	}
	// Local preparation holds no database resources and cannot spend the
	// insert's query budget. A shorter caller deadline still governs both.
	insert, err := prepareUser(email, password, RoleAdmin, mustChange)
	if err != nil {
		return err
	}
	write, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := write.Err(); err != nil {
		return err
	}
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	return pgx.BeginTxFunc(write, pool, opts, func(tx pgx.Tx) error {
		// A second process may have completed setup during preparation.
		if _, err := tx.Exec(write, "LOCK TABLE sage.users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return fmt.Errorf("lock user registration: %w", err)
		}
		var occupied bool
		row := tx.QueryRow(write, "SELECT EXISTS (SELECT FROM sage.users)")
		if err := row.Scan(&occupied); err != nil {
			return fmt.Errorf("check user registration: %w", err)
		}
		if occupied {
			return errBootstrapOccupied
		}
		_, err := insert(write, tx)
		return err
	})
}
