package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// No parallel env mutation. The existing integration cases exercise concurrent
// clients. These tests stop at open so the fixed fixture port stays unused.
const fixtureDocument = `mode: fleet
databases:
  - name: testdb
    host: 127.0.0.1
    port: 5433
    user: postgres
    password: "fixture:@/?&marker"
    database: testdb
    sslmode: disable
`

func setResetFixture(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.yaml")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal("could not prepare fixture config")
	}
	t.Setenv("PG_SAGE_TEST_RESET_CONFIG", path)
	t.Setenv("PG_SAGE_TEST_RESET_PASSWORD", goodPassword)
}

func TestFixtureEnvRequiresExplicitOptInAndPinsTarget(t *testing.T) {
	setResetFixture(t, fixtureDocument)
	t.Setenv("PGHOST", "other.invalid")
	t.Setenv("PGDATABASE", "other")
	t.Setenv("PG_SAGE_DSN", "postgres://other.invalid/other")
	f := &fakeReset{rows: 1}
	var stderr bytes.Buffer
	if run(nil, &stderr, f.deps()) != 2 || f.opened != 0 {
		t.Fatal("environment alone activated reset")
	}
	stderr.Reset()
	deps := f.deps()
	deps.open = func(_ context.Context, dsn string) (*pgxpool.Pool, error) {
		u, err := url.Parse(dsn)
		if err != nil || u.Host != "127.0.0.1:5433" || u.Path != "/testdb" ||
			u.User.Username() != "postgres" || u.RawQuery != "sslmode=disable" {
			t.Fatal("unexpected fixture target")
		}
		if password, ok := u.User.Password(); !ok || password != "fixture:@/?&marker" {
			t.Fatal("database credential was changed")
		}
		f.opened++
		return nil, nil
	}
	if run([]string{"-fixture-env"}, &stderr, deps) != 0 || f.closed != 1 ||
		f.opened != 1 || f.hashed != goodPassword || f.email != "admin@pg-sage.local" {
		t.Fatal("the fixture admin was not reset exactly once")
	}
	if strings.Contains(stderr.String(), goodPassword) || strings.Contains(stderr.String(), "marker") {
		t.Fatal("credential leaked")
	}
}

func TestFixtureEnvRejectsUnverifiedConfiguration(t *testing.T) {
	for _, change := range [][2]string{
		{"mode: fleet", "mode: standalone"},
		{"name: testdb", "name: other"},
		{"database: testdb", "database: other"},
		{"host: 127.0.0.1", "host: other.invalid"},
		{"port: 5433", "port: 5432"},
		{"user: postgres", "user: other"},
		{"sslmode: disable", "sslmode: require"},
		{"fixture:@/?&marker", ""},
		{"fixture:@/?&marker", "${OTHER}"},
		{fixtureDocument, ""},
		{fixtureDocument, "bad: [marker"},
		{fixtureDocument, fixtureDocument + "  - name: testdb\n"},
	} {
		setResetFixture(t, strings.Replace(fixtureDocument, change[0], change[1], 1))
		f := &fakeReset{rows: 1}
		var stderr bytes.Buffer
		code := run([]string{"-fixture-env"}, &stderr, f.deps())
		if code != 2 || f.opened != 0 || !strings.Contains(stderr.String(), "fixture") ||
			strings.Contains(stderr.String(), "marker") {
			t.Fatal("unsafe target, ambiguous config or unredacted failure")
		}
	}
}

func TestFixtureEnvRefusesMixedFlagsAndMissingSecrets(t *testing.T) {
	setResetFixture(t, fixtureDocument)
	for _, args := range [][]string{
		{"-fixture-env", "-dsn", "postgres://other.invalid/other"},
		{"-fixture-env", "-email", "another@example.invalid"},
		{"-fixture-env", "-password", goodPassword},
		{"-fixture-env", "extra"},
	} {
		f := &fakeReset{}
		if run(args, &bytes.Buffer{}, f.deps()) != 2 || f.opened != 0 {
			t.Fatal("mixed modes opened a database")
		}
	}
	for _, secret := range []string{"", "elevenchars", strings.Repeat(" ", 13)} {
		t.Setenv("PG_SAGE_TEST_RESET_PASSWORD", secret)
		f := &fakeReset{}
		if run([]string{"-fixture-env"}, &bytes.Buffer{}, f.deps()) != 2 || f.opened != 0 {
			t.Fatal("missing or invalid fixture password opened a database")
		}
	}
}

func TestFixtureEnvSanitizesDriverFailures(t *testing.T) {
	setResetFixture(t, fixtureDocument)
	for _, stage := range []string{"connect", "hash", "update"} {
		f := &fakeReset{}
		err := errors.New("sensitive-marker-" + goodPassword)
		switch stage {
		case "connect":
			f.openErr = err
		case "hash":
			f.hashErr = err
		case "update":
			f.updateErr = err
		}
		var stderr bytes.Buffer
		if run([]string{"-fixture-env"}, &stderr, f.deps()) != 1 ||
			!strings.Contains(stderr.String(), stage) ||
			strings.Contains(stderr.String(), "sensitive") ||
			strings.Contains(stderr.String(), goodPassword) {
			t.Fatal("missing operation context or leaked credential in fixture diagnostic")
		}
	}
}
