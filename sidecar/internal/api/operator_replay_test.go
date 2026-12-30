//go:build pg19pair

package api

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/facts"
)

const (
	opTable = "CREATE TABLE public.rx_data(k int PRIMARY KEY, payload public.hstore)"
	opRead  = `SELECT count(*), min(k), min(payload::text), min(payload->'color')
        FROM public.rx_data`
)

type opValue struct {
	key            int
	payload, color string
}

type opCatalog struct {
	version string
	offers  []string
	value   opValue
}

func opSeed(t *testing.T, d opDatabase) {
	t.Helper()
	for _, stmt := range []string{
		"CREATE EXTENSION hstore",
		"CREATE EXTENSION astra_patch VERSION '1.0'",
		opTable,
		"INSERT INTO public.rx_data VALUES (19, hstore('color','blue'))",
		"CREATE SCHEMA sage",
		`CREATE TABLE sage.upgrade_briefs (
            id bigserial PRIMARY KEY, database text NOT NULL, target_major integer NOT NULL,
            built_at timestamptz NOT NULL DEFAULT now(), brief jsonb NOT NULL, hash text NOT NULL)`,
		`CREATE TABLE sage.facts (
            id bigint, fact_type text, subject_kind text, subject text, value jsonb, source text,
            proposed_by text, evidence jsonb, rationale text, status text, decided_by text,
            decided_at timestamptz, decision_note text, expires_at timestamptz, expired_reason text,
            proposals int, created_at timestamptz, updated_at timestamptz,
            last_verified_at timestamptz, missing_since timestamptz, expired_by text)`,
	} {
		if _, err := d.pool.Exec(d.ctx, stmt); err != nil {
			t.Fatalf("prepare synthetic operator source on PG%d: %v", d.major, err)
		}
	}
	rows, err := facts.NewStore(d.pool).Confirmed(d.ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("read empty source fact inventory: %v", err)
	}
}

func opReadValue(t *testing.T, row pgx.Row) opValue {
	t.Helper()
	var value opValue
	var count int
	err := row.Scan(&count, &value.key, &value.payload, &value.color)
	if err != nil || count != 1 || value.key != 19 || value.color != "blue" ||
		value.payload != `"color"=>"blue"` {
		t.Fatalf("expected exactly the planted hstore row, got %+v count=%d: %v", value, count, err)
	}
	return value
}

func opClean(t *testing.T, d opDatabase) {
	t.Helper()
	const sql = `SELECT to_regclass('public.rx_data') IS NULL AND to_regnamespace('sage') IS NULL
        AND NOT EXISTS (SELECT FROM pg_extension WHERE extname <> 'plpgsql')`
	var clean bool
	if err := d.pool.QueryRow(d.ctx, sql).Scan(&clean); err != nil || !clean {
		t.Fatalf("receiver retained a replay object, plan or extension: %v", err)
	}
}

func opCatalogRead(t *testing.T, src, dst opDatabase) opCatalog {
	t.Helper()
	opClean(t, dst)
	var c opCatalog
	c.value = opReadValue(t, src.pool.QueryRow(src.ctx, opRead))
	const query = `SELECT count(*), max(extversion) FILTER (WHERE extname='hstore'),
        max(extversion) FILTER (WHERE extname='astra_patch')
        FROM pg_extension WHERE extname <> 'plpgsql'`
	var count int
	var patch string
	err := src.pool.QueryRow(src.ctx, query).Scan(&count, &c.version, &patch)
	if err != nil || count != 2 || c.version == "" || patch != "1.0" {
		t.Fatalf("expected source hstore and astra_patch 1.0 only: %v", err)
	}
	c.offers = opOffer(t, dst, "hstore", c.version)
	if !slices.Contains(c.offers, c.version) || len(opOffer(t, dst, "astra_patch", "2.0")) != 0 {
		t.Fatal("expected a matching hstore offer and no fresh astra_patch")
	}
	const route = `SELECT path FROM pg_catalog.pg_extension_update_paths('astra_patch')
        WHERE source='1.0' AND target='2.0'`
	var path string
	if err := dst.pool.QueryRow(dst.ctx, route).Scan(&path); err != nil || path != "1.0--2.0" {
		t.Fatalf("expected receiver update-only route 1.0--2.0: %v", err)
	}
	return c
}

func opOffer(t *testing.T, dst opDatabase, name, want string) []string {
	t.Helper()
	const q = `SELECT installed_version IS NULL, default_version,
        ARRAY(SELECT version::text FROM pg_available_extension_versions
            WHERE name=$1 ORDER BY version)
        FROM pg_available_extensions WHERE name=$1`
	var empty bool
	var def string
	var offers []string
	err := dst.pool.QueryRow(dst.ctx, q, name).Scan(&empty, &def, &offers)
	if err != nil || !empty || def != want || offers == nil {
		t.Fatalf("expected uninstalled %s with default %s and known offers: %v", name, want, err)
	}
	return offers
}

func opReplay(t *testing.T, d opDatabase, before opValue, prepare bool) string {
	t.Helper()
	tx, err := d.pool.Begin(d.ctx)
	if err != nil {
		t.Fatalf("begin receiver rehearsal: %v", err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("roll back receiver rehearsal: %v", err)
		}
	}()
	if prepare {
		if _, err := tx.Exec(d.ctx, "CREATE EXTENSION hstore"); err != nil {
			t.Fatalf("prepare receiver hstore: %v", err)
		}
	}
	_, err = tx.Exec(d.ctx, opTable)
	if !prepare {
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "42704" || !strings.Contains(pg.Message, "hstore") {
			t.Fatalf("expected unknown hstore type before preparation: %v", err)
		}
		return pg.Code
	}
	if err != nil {
		t.Fatalf("create table after receiver preparation: %v", err)
	}
	const insert = "INSERT INTO public.rx_data VALUES ($1,$2::text::public.hstore)"
	if _, err := tx.Exec(d.ctx, insert, before.key, before.payload); err != nil {
		t.Fatalf("replay the actual source value: %v", err)
	}
	if got := opReadValue(t, tx.QueryRow(d.ctx, opRead)); got != before {
		t.Fatalf("receiver row changed from %+v to %+v", before, got)
	}
	return "ok"
}

func (c opCatalog) unchanged(t *testing.T, src, dst opDatabase) {
	t.Helper()
	if got := opCatalogRead(t, src, dst); !reflect.DeepEqual(c, got) {
		t.Fatalf("source row or package observations changed from %+v to %+v", c, got)
	}
}
