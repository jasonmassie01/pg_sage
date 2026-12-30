package upgradecheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Each database on the copy owns exactly its own database-wide defaults.
const copyDefaultsSQL = storedSettingsStart + ` SELECT v.raw, 'database',
        pg_catalog.quote_ident(d.datname)
 FROM pg_catalog.pg_db_role_setting s
 JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
 CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) v(raw)
 WHERE s.setrole = 0 AND d.datname = pg_catalog.current_database()` + storedSettingsEnd

// Keep U6's exact count, predicate and sampling order. The value used to
// decide compatibility stays in PostgreSQL, outside the returned projection.
const copyNamesSQL = Tag + `SELECT name, source, subject, total FROM (`
const copySampleSQL = `) AS sample(name, value, source, subject, total)
 ORDER BY name COLLATE "C", subject COLLATE "C"`

type copyProbe struct {
	id, title, clear string
	risk             objectRisk
}

func copyProbes() []copyProbe {
	return []copyProbe{
		{
			id: "database_defaults", title: "Database defaults",
			clear: "No incompatible database defaults found in this database.",
			risk:  objectRisk{query: copyNamesSQL + copyDefaultsSQL + copySampleSQL},
		},
		{
			id: "routine_settings", title: "Routine settings",
			clear: "No incompatible routine settings found in this database.",
			risk:  objectRisk{query: copyNamesSQL + routineSettingsSQL + copySampleSQL},
		},
		{
			id: "casts", title: "Casts between uuid and bytea",
			clear: "No conflicting uuid or bytea casts found in this database.",
			risk:  objectRisk{"cast", casts19SQL, cast19Action},
		},
		{
			id: "network_keys", title: "Network index keys",
			clear: "No conflicting btree_gist network keys found in this database.",
			risk:  objectRisk{"btree_gist", network19SQL, network19Action},
		},
	}
}

// ReadCopyChecks inspects the caller's verified, read-only repeatable-read
// snapshot of one PG14–18 source database for a physical upgrade to PG19.
// The caller retains the transaction and must treat any error as an
// interrupted scan, even when prior blockers are returned.
func ReadCopyChecks(ctx context.Context, tx pgx.Tx, major int) ([]Check, error) {
	switch {
	case ctx == nil:
		return nil, errors.New("upgrade copy requires a context")
	case tx == nil:
		return nil, errors.New("upgrade copy requires a snapshot transaction")
	case major < 14 || major > 18:
		return nil, errors.New("upgrade copy requires PostgreSQL 14 through 18 as the source")
	}
	in := input{src: source{major: major}, target: Target{Major: 19, Method: PGUpgrade}}
	names, notes := settingTargets(in)
	var checks []Check
	var observed bool
	for _, probe := range copyProbes() {
		if ctx.Err() != nil {
			break
		}
		c, err := probe.read(ctx, tx, in.target, names, notes)
		// A successful release confirms the observation even when cancellation
		// arrives between release and this loop. Discard an interrupted read.
		if err != nil && ctx.Err() != nil {
			break
		}
		checks = append(checks, c)
		observed = observed || c.Status == Block || c.Status == Pass
		if stop := copyInterruption(err); stop != nil {
			return checks, fmt.Errorf("upgrade copy %s: %w", c.ID, stop)
		}
	}
	err := ctx.Err()
	if err != nil && !observed {
		return nil, err
	}
	return checks, err
}

func (p copyProbe) read(ctx context.Context, tx pgx.Tx, target Target,
	names []string, notes map[string]string) (Check, error) {
	c := Check{ID: p.id, Title: p.title, Status: Pass, Rows: []Row{}}
	cols := []string{"object"}
	var args []any
	if p.risk.kind == "" {
		cols = []string{"name", "source", "object"}
		args = []any{names}
	}
	rows, total, err := readPart(ctx, tx, cols, p.risk.query, args...)
	switch {
	case err != nil:
		c.gap("Could not complete this catalog read. Check this database on the copy again.", err)
	case total == 0:
		c.Reason = p.clear
	case p.risk.kind == "":
		c.Total = total
		settingVerdict(&c, target, notes, rows)
	default:
		c.Rows = rows
		c.recordRisk(p.risk, rows, total)
	}
	return c, err
}

// A savepoint can contain a catalog error. It cannot restore a lost
// connection or snapshot. Preserve the cause's category without returning
// driver diagnostics, SQL text or fields from server error messages.
func copyInterruption(err error) error {
	if err == nil {
		return nil
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded,
		pgx.ErrTxClosed, pgx.ErrTxCommitRollback, io.EOF, io.ErrUnexpectedEOF,
		io.ErrClosedPipe, net.ErrClosed} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		code := pg.Code
		severity := cmp.Or(pg.SeverityUnlocalized, pg.Severity)
		switch {
		case code == "57014":
			return &pgconn.PgError{Code: code, Message: "catalog read canceled"}
		case strings.HasPrefix(code, "08"), strings.HasPrefix(code, "57P0"),
			strings.HasPrefix(code, "25P"), code == "40001", code == "72000",
			severity == "FATAL", severity == "PANIC":
			return &pgconn.PgError{Code: code, Message: "copy snapshot unavailable"}
		default:
			return nil
		}
	}
	var transport net.Error
	var connection *pgconn.ConnectError
	if pgconn.Timeout(err) || (errors.As(err, &transport) && transport.Timeout()) {
		return context.DeadlineExceeded
	}
	if transport != nil || errors.As(err, &connection) || pgconn.SafeToRetry(err) {
		return net.ErrClosed
	}
	return nil
}
