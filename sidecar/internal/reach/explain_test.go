package reach

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/egress"
)

func TestExplainConnectionPrioritizesSQLAndNeverReturnsRawErrors(t *testing.T) {
	at := Endpoint{Host: "localhost", Port: 5432, SSLMode: "disable", InContainer: true}
	pg := func(code string) error { return &pgconn.PgError{Code: code, Message: "private-name"} }
	tls := &pgconn.PgError{Code: "28000", Message: "no encryption for private-name"}
	refused := &net.OpError{Err: syscall.ECONNREFUSED}
	for _, tc := range []struct {
		err  error
		code string
	}{
		{errors.Join(refused, pg("28P01")), "password_refused"},
		{pg("28000"), "machine_not_allowed"}, {tls, "tls_required"},
		{pg("3D000"), "no_such_database"}, {pg("53300"), "too_many_connections"},
		{pg("57P01"), "db_starting"}, {pg("57P02"), "db_starting"}, {pg("57P03"), "db_starting"},
		{errors.New("server refused TLS connection"), "tls_not_offered"},
		{x509.UnknownAuthorityError{}, "tls_certificate"},
		{context.DeadlineExceeded, "timeout"}, {egress.ErrBlocked, "address_blocked"},
		{&net.DNSError{}, "host_not_found"}, {syscall.ENETUNREACH, "no_route"},
		{refused, "refused_in_container"}, {errors.New("private-name"), "db_unknown"},
	} {
		out := Explain(fmt.Errorf("private-name: %w", tc.err), at)
		if out.Code != tc.code || out.Text == "" || out.Todo == "" ||
			strings.Contains(fmt.Sprint(out), "private-name") {
			t.Errorf("%s: %+v", tc.code, out)
		}
	}
	at.Host = "elsewhere"
	if got := Explain(refused, at); got.Code != "refused" {
		t.Fatal(got)
	}
	if got := Explain(nil, at); got != (Reason{}) {
		t.Fatal(got)
	}
}

func TestConnectionReadiness(t *testing.T) {
	for _, tc := range []struct {
		n            int
		replica, can bool
		want         string
	}{
		{130999, false, true, "postgres_too_old"}, {140000, false, true, ""},
		{150002, true, true, "read_only"}, {180002, false, false, "cannot_store"},
	} {
		if got := openReason(tc.n, tc.replica, tc.can); got.Code != tc.want {
			t.Fatal(got)
		}
	}
	for _, host := range []string{"a-pooler.us-east-1.aws.neon.tech", "aws-0.pooler.supabase.com"} {
		result, err := CheckOpen(context.Background(), nil, Endpoint{Host: host, Port: 6543})
		if result.Code != "pooler" || err != nil {
			t.Fatal(host, result, err)
		}
	}
	result, err := CheckOpen(context.Background(), nil, Endpoint{Host: "not-pooler.neon.tech.test"})
	if err == nil || result.Code != "db_unknown" {
		t.Fatal(result, err)
	}
}

// Explain has no shared state. The API integration tests cover pgx and access failure paths.
