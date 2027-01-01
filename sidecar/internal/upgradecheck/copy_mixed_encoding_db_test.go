package upgradecheck

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// One server has one shared inventory. Use sequential subtests so each
// observation contains exactly one deliberately non-ASCII member name.
func TestCopyEncodingSiblings(t *testing.T) {
	const locale = " LC_COLLATE 'C' LC_CTYPE 'C'"
	utf := newDB(t, "ENCODING 'UTF8'"+locale)
	latin := newDB(t, "ENCODING 'LATIN1'"+locale)
	t.Run("UTF8", func(t *testing.T) {
		name := addMixedSibling(t, utf, "ENCODING 'UTF8'"+locale)
		tx, _ := currentCatalog(t, utf)
		rows, err := readCopyMembers(utf.ctx, tx, utf.major)
		found := slices.ContainsFunc(rows, func(d copyDB) bool {
			return d.Name == name && d.OID > 0 && d.Allowed
		})
		if err != nil || !found {
			t.Fatalf("lost a UTF8 sibling entry: %v (present %t)", err, found)
		}
		requireUnreadableMember(t, latin)
	})
	t.Run("SQL_ASCII", func(t *testing.T) {
		addMixedSibling(t, utf, "ENCODING 'SQL_ASCII'"+locale)
		requireUnreadableMember(t, utf)
	})
	if utf.major <= 18 {
		t.Run("MULE_INTERNAL", func(t *testing.T) {
			addMixedSibling(t, utf, "ENCODING 'MULE_INTERNAL'"+locale)
			requireUnreadableMember(t, utf)
		})
	}
}

func addMixedSibling(t *testing.T, d liveDB, opts string) string {
	t.Helper()
	name := "pgsage_x_café_" + randomSuffix(t)
	admin, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Release)
	// CREATE DATABASE requires an identifier. Options are fixed test literals.
	stmt := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize() + " TEMPLATE template0 " + opts
	if _, err := admin.Exec(d.ctx, stmt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropUpgradeDB(t, admin.Conn(), name) })
	return name
}

func requireUnreadableMember(t *testing.T, d liveDB) {
	t.Helper()
	tx, _ := currentCatalog(t, d)
	if err := setCopyEncoding(d.ctx, tx); err != nil {
		t.Fatalf("cannot normalize opening connection: %v", err)
	}
	rows, err := readCopyMembers(d.ctx, tx, d.major)
	if !errors.Is(err, errCatalogEncoding) || len(rows) != 0 {
		t.Errorf("accepted an ambiguous shared name: %d members, %v", len(rows), err)
	}
	checkSurvivingCatalog(t, tx, d.major)
}

func checkSurvivingCatalog(t *testing.T, tx pgx.Tx, major int) {
	t.Helper()
	var size int
	const query = "SELECT count(*) FROM pg_catalog.pg_database"
	if err := tx.QueryRow(t.Context(), query).Scan(&size); err != nil || size < 3 {
		t.Fatalf("independent catalog read failed: %d %v", size, err)
	}
	if major <= 18 {
		shared := readCopyShared(t.Context(), tx, major)
		if len(shared) != 3 || shared[2].Incomplete || shared[2].ID != "checksums" {
			t.Errorf("verified snapshot cannot report checksums: %+v", shared)
		}
	}
}

// The server, not a fake rows.Err, raises each conversion error. Substitute
// only the failing projection. A transaction error must not poison the next read.
type badProjection struct {
	pgx.Tx
	sql string
}

func (q badProjection) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return q.Tx.Query(ctx, q.sql)
}

func (q badProjection) Begin(ctx context.Context) (pgx.Tx, error) {
	next, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = next
	return q, nil
}

func TestCopyEncodingMemberErrors(t *testing.T) {
	d := newDB(t, "ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'")
	for _, tc := range []struct {
		code string
		sql  string
	}{
		{"22021", "SELECT convert_from(decode('ff','hex'),'UTF8')"},
		{"22P05", "SELECT convert_to(chr(955),'LATIN1')"},
		{"22012", "SELECT 1 / 0"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			tx, _ := currentCatalog(t, d)
			rows, err := readCopyMembers(d.ctx, badProjection{tx, tc.sql}, d.major)
			if len(rows) != 0 || sqlState(err) != tc.code {
				t.Fatalf("lost source error %s or returned partial members: %v", tc.code, err)
			}
			if errors.Is(err, errCatalogEncoding) != (tc.code != "22012") {
				t.Errorf("wrong category for %s", tc.code)
			}
			checkSurvivingCatalog(t, tx, d.major)
		})
	}
}
