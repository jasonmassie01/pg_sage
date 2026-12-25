package schema

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/mod/semver"
)

const (
	OldestCompatible = "2.7.0"
	oldestID         = "oldest compatible release"
)

type RequiresRelease struct{ Version string }

func (e *RequiresRelease) Error() string {
	return fmt.Sprintf("This pg_sage is older than its data. Install version %s or newer.", e.Version)
}

func releaseNumber(v string) string {
	v = "v" + strings.TrimPrefix(v, "v")
	if !semver.IsValid(v) {
		return ""
	}
	// A release candidate carries this release's schema.
	return strings.SplitN(semver.Canonical(v), "-", 2)[0]
}

func compatibleRelease(build, floor string) error {
	if floor == "" {
		return nil
	}
	wanted := releaseNumber(floor)
	if wanted == "" {
		return errors.New("invalid oldest compatible release in sage.schema_migrations")
	}
	if current := releaseNumber(build); current != "" && semver.Compare(current, wanted) < 0 {
		return &RequiresRelease{Version: strings.TrimPrefix(wanted, "v")}
	}
	return nil
}

// Run under the same session advisory lock as migrations. Do not even
// create a missing table when another release requires a newer reader.
func readFloor(ctx context.Context, db bootstrapDB) (string, error) {
	var present bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('sage.schema_migrations') IS NOT NULL`).
		Scan(&present); err != nil || !present {
		return "", err
	}
	var floor string
	err := db.QueryRow(ctx, `SELECT pg_sage_version FROM sage.schema_migrations WHERE id=$1`,
		oldestID).Scan(&floor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return floor, compatibleRelease(buildVersion(), floor)
}

func recordFloor(ctx context.Context, db bootstrapDB, previous string) error {
	if semver.Compare(releaseNumber(previous), releaseNumber(OldestCompatible)) >= 0 {
		return nil
	}
	_, err := db.Exec(ctx, `INSERT INTO sage.schema_migrations(id,checksum,pg_sage_version)
 VALUES($1,'',$2) ON CONFLICT(id) DO UPDATE SET pg_sage_version=EXCLUDED.pg_sage_version,
 applied_at=now() WHERE sage.schema_migrations.pg_sage_version=$3`,
		oldestID, OldestCompatible, previous)
	if err != nil {
		return fmt.Errorf("record oldest compatible release: %w", err)
	}
	return nil
}

// Bootstrap also schedules these steps outside runMigrations. Match exact
// identifiers only. The golden ledger test pins coverage of both groups.
func unknownStepCount(entries map[string]string) int {
	known := map[string]bool{
		oldestID: true, ledgerCatalogID: true,
		"ddlConfigColumns": true, "ddlConfigAudit": true,
		"ddlConfigUserKeys": true, "ddlConfigUserKeyValidate": true,
		"ddlIncidentChecks": true, "ddlIncidentLifecycle": true,
		"retentionFKSQL": true, "ddlSnapshotDataAt": true,
		"auditchain.MigrationSQL": true, "ddlSIEMCursorAnchor": true,
		"ddlDataCleanup": true, "auditchain.CheckpointDDL": true,
	}
	for _, step := range migrationSteps() {
		known[step.name] = true
	}
	count := 0
	for id := range entries {
		if !known[id] {
			count++
		}
	}
	return count
}

func reportUnknownSteps(entries map[string]string) {
	if count := unknownStepCount(entries); count > 0 {
		slog.Warn("This pg_sage is older than its data. Newer features are off.",
			"unknown_steps", count)
	}
}
