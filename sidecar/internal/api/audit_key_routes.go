package api

import (
	"crypto/ed25519"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence"
)

// auditEvidenceKeyHandler serves GET /api/v1/audit/evidence/key (audit-10):
// the public half of the evidence-signing key, which an auditor passes to
// pg_sage_sidecar evidence verify --public-key or to openssl. A pack's own
// manifest names its signer too, but a forger would name theirs; this is
// the key to trust. 404 when packs are unsigned.
func auditEvidenceKeyHandler(d AuditDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.EvidenceKey == nil {
			deny(w, "evidence packs are not signed: set encryption_key (the "+
				"sidecar then generates a signing key) or audit.evidence.signing_key_env",
				http.StatusNotFound)
			return
		}
		pub := d.EvidenceKey.Public().(ed25519.PublicKey)
		pemText, err := evidence.MarshalPublicKey(pub)
		if err != nil {
			internalError(w, r, "encode the evidence public key", err)
			return
		}
		source := d.EvidenceKeySource
		if source == "" {
			source = evidence.KeySourceEnv
		}
		var retired []map[string]any
		if d.Control != nil {
			rows, err := d.Control.Query(r.Context(), `SELECT key_id,public_key,retired_at
 FROM sage.retired_key WHERE purpose='evidence' AND retired_at IS NOT NULL
 ORDER BY retired_at DESC`)
			if err != nil {
				internalError(w, r, "read evidence key history", err)
				return
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var key *string
				var at time.Time
				if err := rows.Scan(&id, &key, &at); err != nil {
					internalError(w, r, "read evidence key history", err)
					return
				}
				retired = append(retired, map[string]any{"key_id": id, "public_key": key, "retired_at": at})
			}
			if err := rows.Err(); err != nil {
				internalError(w, r, "read evidence key history", err)
				return
			}
		}
		jsonResponse(w, map[string]any{"key_id": evidence.KeyID(pub), "alg": "Ed25519",
			"retired":        retired,
			"public_key_pem": pemText, "public_key": hex.EncodeToString(pub),
			"source": source})
	}
}
