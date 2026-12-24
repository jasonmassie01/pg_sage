package reach

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/egress"
)

type Endpoint struct {
	Host        string
	Port        int
	SSLMode     string
	InContainer bool
}

// All fields are safe to render. Never include a raw error or connection string.
type Reason struct {
	Code    string `json:"reason"`
	Text    string `json:"text"`
	Todo    string `json:"todo"`
	Details string `json:"details,omitempty"`
}

func reason(code, text, todo string) Reason {
	return Reason{Code: code, Text: text, Todo: todo}
}

func serverReason(pg *pgconn.PgError, at Endpoint) Reason {
	var why Reason
	switch pg.Code {
	case "28P01":
		why = reason("password_refused", "The server refused this user or password.",
			"Check both against the user and password set by the database administrator.")
	case "28000":
		if at.SSLMode == "disable" && strings.Contains(strings.ToLower(pg.Message), "no encryption") {
			why = reason("tls_required", "The server only accepts encrypted connections.",
				"Set Encryption to Required.")
		} else {
			why = reason("machine_not_allowed", "The server does not accept connections from this machine.",
				"Ask your administrator to allow this machine in the database network rules or pg_hba.conf.")
		}
	case "3D000":
		why = reason("no_such_database", "There is no database with this name on the server.",
			"Check the name. Capital letters count.")
	case "57P01", "57P02", "57P03":
		why = reason("db_starting", "The database server is starting.",
			"Wait a minute, then try again.")
	case "53300":
		why = reason("too_many_connections", "The server has no free connection.",
			"Check the connection limit and close idle connections before trying again.")
	default:
		return unknownReason()
	}
	why.Details = "SQLSTATE " + pg.Code
	return why
}

func unknownReason() Reason {
	return reason("db_unknown", "pg_sage could not determine why the connection failed.",
		"Check the database log with the person who runs the server.")
}

func Explain(err error, at Endpoint) Reason {
	var pg *pgconn.PgError
	var dns *net.DNSError
	var tlsErr *tls.CertificateVerificationError
	var certErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalid x509.CertificateInvalidError
	var op *net.OpError
	var network net.Error
	switch {
	case err == nil:
		return Reason{}
	case errors.As(err, &pg):
		return serverReason(pg, at)
	case errors.Is(err, egress.ErrBlocked):
		return reason("address_blocked", "pg_sage does not connect to this address.",
			"Use the address of the database server.")
	case errors.As(err, &dns):
		return reason("host_not_found", "There is no server with this name.",
			"Check the spelling of the server name.")
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH):
		return reason("no_route", "This machine has no route to that server.",
			"Check network access. For Supabase without IPv6, use the session pooler on port 5432.")
	case errors.As(err, &tlsErr) || errors.As(err, &certErr) || errors.As(err, &hostErr) ||
		errors.As(err, &invalid):
		return reason("tls_certificate", "The server certificate could not be checked.",
			"Check the host name and use the certificate from your provider.")
	case strings.Contains(err.Error(), "server refused TLS connection"):
		return reason("tls_not_offered", "This server does not offer encryption.",
			"Use a server with encryption or check the local connection settings.")
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		return reason("timeout", "The server did not answer.",
			"Check the firewall and network. Try running pg_sage where your application runs.")
	case errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &op):
		if at.InContainer && (strings.EqualFold(at.Host, "localhost") ||
			net.ParseIP(strings.Trim(at.Host, "[]")).IsLoopback()) {
			return reason("refused_in_container", "Inside a container, localhost means the container itself.",
				"For a database on the host, use host.docker.internal and check the host mapping.")
		}
		return reason("refused", "Nothing answers at this address and port.",
			"Check that Postgres is running and that the port is right.")
	}
	return unknownReason()
}

func poolerReason() Reason {
	return reason("pooler", "This address shares connections between users.",
		"Use the direct address of the database.")
}

func knownPooler(at Endpoint) bool {
	host := strings.TrimSuffix(strings.ToLower(at.Host), ".")
	return strings.Contains(strings.SplitN(host, ".", 2)[0], "-pooler") &&
		strings.HasSuffix(host, ".neon.tech") || at.Port == 6543 &&
		(strings.HasSuffix(host, ".supabase.com") || strings.HasSuffix(host, ".supabase.co"))
}

func openReason(version int, replica, store bool) Reason {
	switch {
	case version < 140000:
		return reason("postgres_too_old",
			fmt.Sprintf("This server runs Postgres %d. pg_sage needs 14 or newer.", version/10000),
			"Update the server first.")
	case replica:
		return reason("read_only",
			"This is a read-only copy. pg_sage keeps its notes in the database.",
			"Connect the main server.")
	case !store:
		return reason("cannot_store", "This user cannot store notes in this database.",
			"Ask the administrator to give the monitoring user permission to create objects in schema sage.")
	}
	return Reason{}
}

// CheckOpen runs only during setup. A transaction pooler can expose the same
// backend on two open clients, making a session-level lease unsafe. Keep the
// approved host and dial function from the first connection for the second.
func CheckOpen(ctx context.Context, conn *pgx.Conn, at Endpoint) (Reason, error) {
	if knownPooler(at) {
		return poolerReason(), nil
	}
	if conn == nil || conn.IsClosed() {
		return unknownReason(), errors.New("no open connection")
	}
	var version, pid int
	var replica, store bool
	err := conn.QueryRow(ctx, `/* pg_sage connect check */
 SELECT pg_catalog.current_setting('server_version_num')::int,
 pg_catalog.pg_is_in_recovery(),pg_catalog.pg_backend_pid(),
 COALESCE(pg_catalog.has_schema_privilege(pg_catalog.to_regnamespace('sage')::oid,'CREATE'),
 pg_catalog.has_database_privilege(pg_catalog.current_database(),'CREATE'))`).Scan(
		&version, &replica, &pid, &store)
	if err != nil {
		return Explain(err, at), err
	}
	if why := openReason(version, replica, store); why.Code != "" {
		return why, nil
	}
	second, err := pgx.ConnectConfig(ctx, conn.Config())
	if err != nil {
		return Explain(err, at), err
	}
	defer func() { _ = second.Close(ctx) }()
	var other int
	if err = second.QueryRow(ctx, `/* pg_sage */ SELECT pg_catalog.pg_backend_pid()`).Scan(&other); err != nil {
		return Explain(err, at), err
	}
	if pid == other {
		return poolerReason(), nil
	}
	return Reason{}, nil
}
