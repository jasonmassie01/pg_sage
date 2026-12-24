package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/crypto"
	"github.com/pg-sage/sidecar/internal/store"
)

// Called under secretsMu. Only a missing file with a positive id and
// no dependent credentials is eligible. A different file, an explicit key,
// an uncertain mount or an unreadable catalog stays a recovery issue.
func renewEmptyInstall(ctx context.Context, p *pgxpool.Pool, old string) (*controlKeySet, error) {
	var next *controlKeySet
	var source = startupKeys
	err := pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		var current string
		var salt []byte
		if err := tx.QueryRow(ctx, `SELECT generated_key_id,kdf_salt FROM sage.crypto_meta
    WHERE id=1 FOR UPDATE NOWAIT`).Scan(&current, &salt); err != nil {
			return err
		}
		if current != old {
			return errGeneratedKeyMissing
		}
		ok, err := store.MayRenewEmptyInstall(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			return errGeneratedKeyMissing
		}
		if err := retireMachineKeys(ctx, tx, old); err != nil {
			return err
		}
		source.key, err = createEncryptionKeyFile(source.Path)
		if err != nil {
			return err
		}
		source.Source = keySourceGenerated
		next, err = deriveControlKeys(source.key, "", salt)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE sage.crypto_meta SET generated_key_id=$1 WHERE id=1`,
			next.kr.ActiveKeyID())
		if err != nil {
			return err
		}
		return auth.RecordAuthAudit(ctx, tx, auth.AuthAuditEvent{Event: "unused_key_replaced",
			Detail: map[string]any{"reason": "lost file, no saved secrets"}})
	})
	if err != nil {
		return nil, fmt.Errorf("%w: restore the original file before saving secrets: %w",
			errGeneratedKeyMissing, err)
	}
	startupKeys = source
	cfg.EncryptionKey = source.key
	logInfo("security", "Renewed the missing generated key. No stored credentials were affected.")
	return next, nil
}

func retireMachineKeys(ctx context.Context, tx pgx.Tx, old string) error {
	for _, item := range []struct{ purpose, read, remove string }{
		{"evidence", `SELECT key_id,sealed FROM sage.evidence_signing_key WHERE id=1`,
			`DELETE FROM sage.evidence_signing_key WHERE id=1`},
		{"workload_hash", `SELECT 'workload-'||generated_key_id,sealed
   FROM sage.workload_pseudonym_key JOIN sage.crypto_meta USING(id) WHERE id=1`,
			`DELETE FROM sage.workload_pseudonym_key WHERE id=1`},
	} {
		var id, sealed string
		err := tx.QueryRow(ctx, item.read).Scan(&id, &sealed)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		by, err := crypto.SealedKeyID(sealed)
		if err != nil || by != old {
			return errGeneratedKeyMissing
		}
		_, err = tx.Exec(ctx, `INSERT INTO sage.retired_key(key_id,purpose,retired_at,retired_by,reason)
     VALUES($1,$2,now(),'startup','lost generated key')
     ON CONFLICT(key_id) DO UPDATE SET retired_at=now(),retired_by='startup',
       reason='lost generated key'`, id, item.purpose)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, item.remove); err != nil {
			return err
		}
	}
	return nil
}
