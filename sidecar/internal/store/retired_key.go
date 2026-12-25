package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/notify"
)

// Only automatically replace a lost generated key when no person or
// dependent database relies on it. Prevent a concurrent first secret
// write or a second startup racing this decision. Never wait on a writer.
func MayRenewEmptyInstall(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, `LOCK TABLE sage.config,sage.notification_channels,
   sage.databases,sage.evidence_signing_key,sage.workload_pseudonym_key,
   sage.fleet_leader_lease IN SHARE ROW EXCLUSIVE MODE NOWAIT`); err != nil {
		return false, fmt.Errorf("reserve an unused key: %w", err)
	}
	var empty bool
	err := tx.QueryRow(ctx, `SELECT
   NOT EXISTS(SELECT FROM sage.config WHERE (key=ANY($1) OR value LIKE 'sage-enc:v1:%')
    AND value<>'')
   AND NOT EXISTS(SELECT FROM sage.notification_channels AS c WHERE
     jsonb_typeof(c.config)<>'object' OR EXISTS (
       SELECT FROM jsonb_each_text(CASE WHEN jsonb_typeof(c.config)='object'
       THEN c.config ELSE '{}'::jsonb END) e
       WHERE (e.key=ANY($2) OR e.value LIKE 'sage-enc:v1:%') AND e.value<>''))
   AND NOT EXISTS(SELECT FROM sage.databases WHERE
     octet_length(password_enc)>0 OR octet_length(action_password_enc)>0)
   AND NOT EXISTS(SELECT FROM sage.fleet_leader_lease WHERE expires_at>now())`,
		secretConfigKeys(), notify.SecretConfigKeys).Scan(&empty)
	return empty, err
}
