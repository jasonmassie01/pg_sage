package upgradecheck

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/catalogread"
)

// ScanCopy reads one operator-selected offline Unix socket. A physical
// rehearsal still needs shared catalog, configuration and target checks.
func ScanCopy(ctx context.Context, o CopyOptions) CopyReport {
	if ctx == nil || o.Validate() != nil || ctx.Err() != nil {
		return surveyCopy(ctx, o, nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return surveyCopy(ctx, o, o.read)
}

// Configure an explicit socket before opening a database. Never interpret a
// database name from the catalog as a connection string or list of hosts.
func (o CopyOptions) connect(ctx context.Context, database string) (*pgx.Conn, error) {
	params := url.Values{"host": {o.Socket}, "port": {strconv.Itoa(o.Port)},
		"dbname": {o.Database}, "sslmode": {"disable"}}
	cfg, err := pgx.ParseConfig("postgresql:///?" + params.Encode())
	if err != nil {
		return nil, err
	}
	if cfg.Host != o.Socket || int(cfg.Port) != o.Port {
		return nil, errors.New("expected the selected Unix socket")
	}
	cfg.Database = database
	cfg.Fallbacks = nil
	cfg.ConnectTimeout = 3 * time.Second
	cfg.RuntimeParams = map[string]string{
		"application_name":              "pg_sage upgrade-copy",
		"default_transaction_read_only": "on",
		"client_encoding":               "UTF8",
		"statement_timeout":             "5000",
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func (o CopyOptions) read(ctx context.Context, q copyRequest) (s copySnapshot, err error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	conn, err := o.connect(ctx, q.DB.Name)
	if err != nil {
		return s, err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		err = errors.Join(err, conn.Close(closeCtx))
	}()
	tx, err := catalogread.BeginSnapshot(ctx, conn, Tag, DefaultStatementTimeout)
	if err != nil {
		return s, err
	}
	defer func() { err = errors.Join(err, tx.Rollback(ctx)) }()
	err = tx.QueryRow(ctx, copyIdentitySQL).Scan(&s.ID.System, &s.ID.Version, &s.ID.Started,
		&s.DB.OID, &s.DB.Name, &s.DB.Allowed, &s.DB.Template)
	if err != nil {
		return s, err
	}
	if s.ID.Version/10000 != o.SourceMajor || s.DB.Name != q.DB.Name ||
		(q.Expected != (copyServer{}) && (q.Expected != s.ID || q.DB != s.DB)) {
		return s, errors.New(copyDrift)
	}
	if q.Inventory {
		s.Members, err = readCopyMembers(ctx, tx, o.SourceMajor)
		if q.Runbook && err == nil && q.Expected == (copyServer{}) && s.valid(o) {
			s.Shared = readCopyShared(ctx, tx, o.SourceMajor)
		}
	} else {
		s.Checks, err = ReadCopyChecks(ctx, tx, o.SourceMajor)
		if q.Runbook && err == nil {
			s.Text, err = readCopyText(ctx, tx, s.DB, s.ID)
		}
	}
	return s, err
}

// Check every connection before relying on this snapshot. A full timestamp
// in microseconds distinguishes restarts without depending on time zone text.
const copyIdentitySQL = Tag + `SELECT ctl.system_identifier::text,
 pg_catalog.current_setting('server_version_num')::int,
 (extract(epoch FROM pg_catalog.pg_postmaster_start_time())*1000000)::bigint,
 d.oid, d.datname, ` + databaseOpen19SQL + `, d.datistemplate
 FROM pg_catalog.pg_control_system() ctl CROSS JOIN pg_catalog.pg_database d
 WHERE d.datname=pg_catalog.current_database()
 AND pg_catalog.inet_client_addr() IS NULL
 AND pg_catalog.current_setting('listen_addresses')=''
 AND pg_catalog.current_setting('transaction_read_only')='on'
 AND NOT pg_catalog.pg_is_in_recovery()`

func readCopyMembers(ctx context.Context, tx pgx.Tx, major int) ([]copyDB, error) {
	const selectDB = Tag + `SELECT d.oid,d.datname,` + databaseOpen19SQL + `,d.datistemplate
 FROM pg_catalog.pg_database d WHERE `
	sql := selectDB + upgradeDatabaseSQL(major) + " ORDER BY d.oid LIMIT $1"
	rows, err := tx.Query(ctx, sql, maxCopyDatabases+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dbs []copyDB
	for rows.Next() {
		var d copyDB
		if err := rows.Scan(&d.OID, &d.Name, &d.Allowed, &d.Template); err != nil {
			return nil, err
		}
		dbs = append(dbs, d)
	}
	// A partial row stream is not a usable inventory. A later failure to
	// close the snapshot must not erase the fully consumed inventory.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return dbs, nil
}
