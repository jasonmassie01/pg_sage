package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Stateless field validation. API tests cover the real store and simultaneous repairs.
func TestReservedAliasStore(t *testing.T) {
	ds := NewDatabaseStore(nil, nil)
	for _, name := range []string{"all", ".", ".."} {
		in := validInput()
		in.Name = name
		_, err := ds.Create(t.Context(), in, 1)
		_, periodic := ds.CreateObserveOnly(t.Context(), in, 1)
		_, preview := ds.GetUpdateConnectionString(t.Context(), 1, in)
		for _, refusal := range []error{err, periodic, preview, ds.Update(t.Context(), 1, in)} {
			if !errors.Is(refusal, ErrValidation) || !strings.Contains(refusal.Error(), "reserved") {
				t.Errorf("name %q: missing validation refusal: %v", name, refusal)
			}
		}
		in.Name, in.DatabaseName = "orders", name
		if err := validateInput(in, true); err != nil {
			t.Errorf("physical name %q: %v", name, err)
		}
	}
}

// Parse exactly what observation and action connections receive. pgx removes
// every leading slash in URL paths, so plain /sales silently becomes sales.
func TestReservedAliasPhysicalRoundTrip(t *testing.T) {
	for _, name := range []string{"sales", "/sales", "//sales", ".", "..", "all", "a b",
		"a/b", "100%", "?db", "café"} {
		dsn := databaseConnectionString("db.example.test", 5432, name, "watch", "", "require")
		got, err := pgx.ParseConfig(dsn)
		if err != nil || got.Database != name || got.User != "watch" ||
			got.Host != "db.example.test" || got.Port != 5432 {
			t.Errorf("physical database %q was rejected or redirected", name)
		}
	}
}
