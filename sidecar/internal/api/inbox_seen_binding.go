package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/provider"
)

// A durable identity covers the control registration and observed runtime
// endpoint. Its digest stays in the control database. Never hash the whole
// config or a DSN, which would include credentials and mutable preferences.
type visitIdentity struct {
	Name          string
	ID            int
	CreatedAt     time.Time
	StandaloneOID uint32
	Host          string
	Port          int
	Database      string
	Role          string
	Provider      string
	Resource      config.CloudResourceConfig
	Cluster       config.CNPGConfig
}

// A tab receives an opaque comparison value for this user, database row
// version and runtime. It confers no authority. Restart invalidates open
// tabs, while the durable identity above lets a fresh GET resume the visit.
var visitProcessKey = []byte(rand.Text())

func (i visitIdentity) keys(inst *fleet.DatabaseInstance, revision string, user int,
	created time.Time) ([]byte, string, error) {
	b, err := json.Marshal(i)
	if err != nil {
		return nil, "", err
	}
	key := sha256.Sum256(b)
	mac := hmac.New(sha256.New, visitProcessKey)
	// Even two runtime generations carrying the same timestamp are distinct.
	if _, err := fmt.Fprintf(mac, "%x.%d.%d.%s.%d.%p", key, user, created.UnixMicro(), revision,
		inst.RegisteredAt.UnixNano(), inst); err != nil {
		return nil, "", fmt.Errorf("encode inbox visit binding: %w", err)
	}
	return key[:], hex.EncodeToString(mac.Sum(nil)), nil
}

// The caller holds the manager's lifecycle reservation until commit. The
// pool configuration is a local copy. No connection to a member is opened.
func (s pgInboxSeen) visitTarget(name string) (*fleet.DatabaseInstance, visitIdentity, error) {
	inst := s.mgr.GetInstance(name)
	if inst == nil || inst.Pool == nil || inst.Name != name || inst.DatabaseID < 0 ||
		inst.RegisteredAt.IsZero() {
		return nil, visitIdentity{}, pgx.ErrNoRows
	}
	if inst.DatabaseID == 0 {
		c := s.mgr.Config()
		if c == nil || c.Mode != "standalone" || multiDatabaseMode(c) ||
			inst.Pool != s.pool || s.mgr.InstanceCount() != 1 {
			return nil, visitIdentity{}, pgx.ErrNoRows
		}
	} else {
		for alias, other := range s.mgr.Instances() {
			if alias != name && other != nil && other.DatabaseID == inst.DatabaseID {
				return nil, visitIdentity{}, pgx.ErrNoRows
			}
		}
	}
	cfg := inst.ConfigSnapshot()
	status := inst.SnapshotStatus()
	c := inst.Pool.Config().ConnConfig
	p, ok := visitProvider(cfg, status)
	if !ok || !status.Connected || status.DatabaseName != "" && status.DatabaseName != name ||
		cfg.Name != "" && cfg.Name != name || cfg.Host != "" && cfg.Host != c.Host ||
		cfg.Port != 0 && cfg.Port != int(c.Port) || cfg.Database != "" && cfg.Database != c.Database ||
		cfg.User != "" && cfg.User != c.User || c.Database == "" || c.Host == "" || c.User == "" {
		return nil, visitIdentity{}, pgx.ErrNoRows
	}
	identity := visitIdentity{Name: name, ID: inst.DatabaseID, Host: c.Host, Port: int(c.Port),
		Database: c.Database, Role: c.User, Provider: p, Resource: cfg.CloudResource, Cluster: cfg.CNPG}
	return inst, identity, nil
}

func visitProvider(cfg config.DatabaseConfig, status *fleet.InstanceStatus) (string, bool) {
	p := provider.Canonical(status.Platform)
	capability := status.Capabilities.Provider
	if p == "" || capability != "" && provider.Canonical(capability) != p {
		return "", false
	}
	// Startup recognizes a self-managed cluster with both CNPG names.
	if cfg.CNPG.Enabled() {
		return p, p == provider.CNPG && cfg.CNPG.Namespace != "" && cfg.CNPG.Cluster != "" &&
			(cfg.Provider == "" || cfg.Provider == "self-managed")
	}
	return p, cfg.Provider == "" || provider.Canonical(cfg.Provider) == p
}

// A POST holds the matching metadata row against replacement, disable,
// retarget and deletion through the cursor upsert. A GET uses a consistent
// read-only snapshot. Neither path resolves an alias to an arbitrary pool.
func (i *visitIdentity) bind(ctx context.Context, tx pgx.Tx, mark bool) (string, error) {
	if i.ID == 0 {
		err := tx.QueryRow(ctx, `SELECT oid FROM pg_catalog.pg_database
			WHERE datname=current_database() AND datname::text=$1`, i.Database).
			Scan(&i.StandaloneOID)
		return "", err
	}
	sql := `SELECT created_at, xmin::text FROM sage.databases
		WHERE id=$1 AND name=$2 AND enabled AND tier='full' AND isfinite(created_at)
		  AND host=$3 AND port=$4 AND database_name=$5 AND username=$6`
	if mark {
		sql += " FOR SHARE"
	}
	var revision string
	err := tx.QueryRow(ctx, sql, i.ID, i.Name, i.Host, i.Port, i.Database, i.Role).
		Scan(&i.CreatedAt, &revision)
	i.CreatedAt = i.CreatedAt.UTC()
	return revision, err
}
