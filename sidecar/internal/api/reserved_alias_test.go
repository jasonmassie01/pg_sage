package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestReservedAliasAPI(t *testing.T) {
	for _, name := range []string{"", "all", ".team", "ALL", "...", "orders.eu-1"} {
		if err := validateDatabaseParam(name); err != nil {
			t.Errorf("valid query scope %q: %v", name, err)
		}
	}
	for _, alias := range []string{"all", ".", ".."} {
		if alias != "all" && validateDatabaseParam(alias) == nil {
			t.Errorf("accepted browser-normalized path %q", alias)
		}
		deps := &DatabaseDeps{ApplyCreate: func(context.Context, store.DatabaseInput, int) (
			*store.DatabaseRecord, error) {
			t.Error("bad name reached the runtime hook")
			return &store.DatabaseRecord{}, nil
		}}
		body := fmt.Sprintf(`{"name":%q,"database_name":"all"}`, alias)
		w := callDB(t, createManagedDBHandler(deps), "POST", "", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "reserved") {
			t.Errorf("create %q = %d, expected reserved name refusal", alias, w.Code)
		}
		n := 0
		row := []string{alias, "localhost", "5432", "all", "user", "fixture", "require"}
		err := importOneRow(t.Context(), store.NewDatabaseStore(nil, nil), row, 7, 1, &n)
		if err == nil || err.Row != 7 || n != 0 || !strings.Contains(err.Error, "reserved") {
			t.Errorf("CSV failed to identify reserved alias %q on row 7", alias)
		}
	}
}

type aliasFixture struct {
	h             http.Handler
	pool          *pgxpool.Pool
	fleet         *fleet.DatabaseManager
	id            int
	path, updated string
}

func legacyAliasDatabase(t *testing.T) (*pgxpool.Pool, int) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "bad_alias"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var id int
	err = pool.QueryRow(ctx, `INSERT INTO sage.databases
		(name, host, database_name, username, password_enc, trust_level, execution_mode)
		VALUES ('all','alias.invalid','..','fixture',decode('12','hex'),'advisory','approval')
		RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO sage.databases
		(name, host, database_name, username, password_enc)
		VALUES ('sibling','other.invalid','all','fixture',decode('34','hex'))`); err != nil {
		t.Fatal(err)
	}
	return pool, id
}

func legacyAlias(t *testing.T) aliasFixture {
	t.Helper()
	pool, id := legacyAliasDatabase(t)
	deps := &DatabaseDeps{
		Store: store.NewDatabaseStore(pool, nil), Fleet: fleet.NewManager(config.DefaultConfig()),
		ApplyUpdate: func(context.Context, int, store.DatabaseRecord, store.DatabaseInput) (
			*store.DatabaseRecord, error) {
			t.Error("repair attempted a runtime connection or general update")
			return &store.DatabaseRecord{}, nil
		},
	}
	mux := http.NewServeMux()
	registerDatabaseRoutes(mux, deps)
	f := aliasFixture{h: injectCharRole(mux), pool: pool, id: id, fleet: deps.Fleet,
		path: "/api/v1/databases/managed/" + strconv.Itoa(id)}
	req := httptest.NewRequest("GET", f.path, nil)
	req.Header.Set("X-Char-Role", "admin")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	got := decodeRecord(t, w)
	if w.Code != 200 || got["name"] != "all" || got["database_name"] != ".." ||
		got["alias_error"] == nil || got["id_text"] != strconv.Itoa(id) {
		t.Errorf("legacy row is not flagged for repair by registration ID, HTTP %d", w.Code)
	}
	f.updated, _ = got["updated_at"].(string)
	if f.updated == "" {
		t.Fatal("missing update revision")
	}
	return f
}

func (f aliasFixture) put(role, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", f.path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Char-Role", role)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	return w
}

func (f aliasFixture) body(newName string) string {
	return fmt.Sprintf(`{"alias_repair":{"previous_name":"all","updated_at":%q,`+
		`"name":%q,"keep_offline":true}}`, f.updated, newName)
}

func TestReservedAliasRepairRefusals(t *testing.T) {
	f := legacyAlias(t)
	good := f.body("orders")
	for _, tc := range []struct {
		role, body string
		status     int
	}{
		{"viewer", good, 403}, {"operator", good, 403},
		{"admin", f.body("."), 400}, {"admin", f.body("all"), 400},
		{"admin", f.body("sibling"), 409},
		{"admin", strings.Replace(good, `"all"`, `".."`, 1), 409},
		{"admin", strings.Replace(good, f.updated, time.Unix(0, 0).UTC().Format(time.RFC3339), 1), 409},
		{"admin", strings.Replace(good, "true", "false", 1), 400},
		{"admin", strings.Replace(good, "name", "Name", 1), 400},
		{"admin", strings.Replace(good, f.updated, "0001-01-01T00:00:00Z", 1), 400},
		{"admin", strings.Replace(good, f.updated, "2026-12-12T11:20:20.000000123Z", 1), 400},
		{"admin", strings.Replace(good, `"name"`, `"name":"duplicate","name"`, 1), 400},
		{"admin", `{"alias_repair":null}`, 400},
		{"admin", `{"alias_repair":{}}`, 400},
		{"admin", `{"alias_repair":`, 400},
		{"admin", good + `{}`, 400},
		{"admin", strings.Replace(good, "{", `{"database_name":"other",`, 1), 400},
		{"admin", `{"name":"orders","trust_level":"advisory","execution_mode":"approval"}`, 409},
	} {
		if w := f.put(tc.role, tc.body); w.Code != tc.status || w.Body.Len() == 0 {
			t.Errorf("%s with %s: status %d, expected %d and explanation", tc.role, tc.body,
				w.Code, tc.status)
		}
	}
	f.check(t, "all", true)
}

func TestReservedAliasRepairSingleWinner(t *testing.T) {
	f := legacyAlias(t)
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{"orders", "archive"} {
		go func() { results <- f.put("admin", f.body(name)) }()
	}
	a, b := <-results, <-results
	if a.Code != 200 {
		a, b = b, a
	}
	if a.Code != 200 || b.Code != 409 {
		t.Fatalf("concurrent repairs = %d and %d, expected exactly one commit", a.Code, b.Code)
	}
	got := decodeRecord(t, a)
	name, _ := got["name"].(string)
	if (name != "orders" && name != "archive") || got["alias_error"] != nil ||
		got["enabled"] != false || got["id_text"] != strconv.Itoa(f.id) ||
		got["database_name"] != ".." || got["updated_at"] == f.updated {
		t.Fatal("wrong repair result or automatic activation")
	}
	if replay := f.put("admin", f.body("other")); replay.Code != 409 {
		t.Fatalf("stale repair replay: %d", replay.Code)
	}
	f.check(t, name, false)
}

func (f aliasFixture) check(t *testing.T, name string, enabled bool) {
	t.Helper()
	var ok bool
	err := f.pool.QueryRow(t.Context(), `SELECT count(*)=2
		AND bool_or(id=$1 AND name=$2 AND enabled=$3 AND database_name='..'
			AND password_enc=decode('12','hex') AND host='alias.invalid'
			AND trust_level='advisory' AND execution_mode='approval')
		AND bool_or(name='sibling' AND host='other.invalid' AND database_name='all'
			AND password_enc=decode('34','hex') AND enabled)
		FROM sage.databases`, f.id, name, enabled).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("stored identity, authority or sibling changed: %v", err)
	}
}

func TestReservedAliasRepairActive(t *testing.T) {
	f := legacyAlias(t)
	const name = "in-use"
	live := &fleet.DatabaseInstance{Name: name, DatabaseID: f.id + 100}
	f.fleet.RegisterInstance(live)
	if w := f.put("admin", f.body(name)); w.Code != 409 || f.fleet.GetInstance(name) != live {
		t.Fatalf("occupied alias takeover returned %d", w.Code)
	}
	old := &fleet.DatabaseInstance{Name: "still-alive", DatabaseID: f.id}
	f.fleet.RegisterInstance(old)
	if w := f.put("admin", f.body("new")); w.Code != 409 ||
		f.fleet.GetInstance(old.Name) != old || f.fleet.GetInstance("new") != nil {
		t.Fatalf("active registration repair returned %d", w.Code)
	}
	f.check(t, "all", true)
}

func TestReservedAliasDiscoveryQuarantined(t *testing.T) {
	pool, id := legacyAliasDatabase(t)
	s := store.NewDatabaseStore(pool, nil)
	m := store.DiscoveredMember{Name: "fresh", DatabaseName: "all", Source: "test",
		Owner: "test", ExpiresAt: time.Now().Add(time.Hour)}
	ctx := t.Context()
	for _, check := range []string{"ambiguous", "disabled"} {
		next, err := s.CreateDiscovered(ctx, id, m)
		if next != 0 || err == nil || !strings.Contains(err.Error(), "credential member") {
			t.Fatalf("%s source reached credentials or enrolled a member: %d %v", check, next, err)
		}
		if _, err := pool.Exec(ctx, `UPDATE sage.databases SET name='legacy', enabled=false
			WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReservedAliasRepairAuthority(t *testing.T) {
	f := legacyAlias(t)
	ctx := t.Context()
	user := inboxSeenUser(t, f.pool, "alias@example.test")
	_, err := f.pool.Exec(ctx, `INSERT INTO sage.user_database_grants
		(user_id, database_name, role) VALUES ($1,'all','viewer'), ($1,'retired','operator')`, user)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.pool.Exec(ctx, `INSERT INTO sage.action_queue
		(database_id, proposed_sql, action_risk, status, identity_key)
		VALUES ($1,'SELECT 1','moderate','pending','all:handoff'),
		       ($1,'SELECT 2','moderate','approved','all:approval')`, f.id)
	if err != nil {
		t.Fatal(err)
	}
	if w := f.put("admin", f.body("retired")); w.Code != 409 {
		t.Fatalf("adopted a retired alias with standing grants: %d", w.Code)
	}
	f.check(t, "all", true)
	if w := f.put("admin", f.body("fresh")); w.Code != 200 {
		t.Fatalf("unused alias refused: %d", w.Code)
	}
	f.check(t, "fresh", false)
	var ok bool
	err = f.pool.QueryRow(ctx, `SELECT
		(SELECT count(*)=2 AND bool_or(database_name='all' AND role='viewer')
		 AND bool_or(database_name='retired' AND role='operator')
		 FROM sage.user_database_grants WHERE user_id=$1)
		AND
		(SELECT count(*)=2 AND bool_or(status='pending' AND identity_key='all:handoff')
		 AND bool_or(status='approved' AND identity_key='all:approval')
		 FROM sage.action_queue WHERE database_id=$2)`, user, f.id).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("grant or action custody changed: %v", err)
	}
}

func TestReservedAliasStalePromotion(t *testing.T) {
	pool, id := legacyAliasDatabase(t)
	s := store.NewDatabaseStore(pool, nil)
	ctx := t.Context()
	if err := s.SetTier(ctx, id, store.TierObserveOnly); err != nil {
		t.Fatalf("demotion refused: %v", err)
	}
	for _, name := range []string{"all", "offline"} {
		if name == "offline" {
			_, err := pool.Exec(ctx, `UPDATE sage.databases SET name=$1, enabled=false
				WHERE id=$2`, name, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SetTier(ctx, id, store.TierFull); err == nil ||
			!strings.Contains(err.Error(), "promotion") {
			t.Fatalf("stale policy promoted %q: %v", name, err)
		}
		if rec, err := s.Get(ctx, id); err != nil || rec.Tier != store.TierObserveOnly {
			t.Fatalf("stale promotion changed tier for %q: %v", name, err)
		}
	}
}

// This guarded operator statement is reproduced in docs/database-aliases.md.
// Test it with actual Postgres types and revisions, independently of the API.
const reviewedAliasResume = `
UPDATE sage.databases SET enabled=true, trust_level='observation', execution_mode='manual',
    updated_at=clock_timestamp()
WHERE id=$1 AND name=$2 AND updated_at=$3 AND NOT enabled
  AND host=$4 AND port=$5 AND database_name=$6 AND discovered_source IS NULL
  AND name COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,63}$' AND name NOT IN ('all', '.', '..')
  AND NOT EXISTS (SELECT 1 FROM sage.user_database_grants WHERE database_name=$2)
RETURNING id, name, host, port, database_name, trust_level, execution_mode, updated_at;`

func TestReservedAliasReviewedResume(t *testing.T) {
	f := legacyAlias(t)
	ctx := t.Context()
	w := f.put("admin", f.body("fresh"))
	if w.Code != 200 {
		t.Fatalf("repair refused: %d", w.Code)
	}
	s := store.NewDatabaseStore(f.pool, nil)
	rec, err := s.Get(ctx, f.id)
	if err != nil || rec.Enabled || rec.Name != "fresh" {
		t.Fatalf("repair did not keep the registration offline: %v", err)
	}
	run := func(id int, physical string, revision time.Time, want int64) {
		t.Helper()
		tag, err := f.pool.Exec(ctx, reviewedAliasResume,
			id, rec.Name, revision, rec.Host, rec.Port, physical)
		if err != nil || tag.RowsAffected() != want {
			t.Fatalf("resume affected %d, expected %d: %v", tag.RowsAffected(), want, err)
		}
	}
	run(rec.ID+1, rec.DatabaseName, rec.UpdatedAt, 0)
	run(rec.ID, "wrong", rec.UpdatedAt, 0)
	run(rec.ID, rec.DatabaseName, rec.UpdatedAt.Add(time.Second), 0)
	run(rec.ID, rec.DatabaseName, rec.UpdatedAt, 1)
	run(rec.ID, rec.DatabaseName, rec.UpdatedAt, 0)
	got, err := s.Get(ctx, rec.ID)
	if err != nil || !got.Enabled || got.Name != rec.Name || got.DatabaseName != ".." ||
		got.TrustLevel != "observation" || got.ExecutionMode != "manual" {
		t.Fatalf("review did not restore a manual observation only: %v", err)
	}
}
