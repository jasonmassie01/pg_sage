package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

func removalFixture(t *testing.T) (*DatabaseDeps, int) {
	t.Helper()
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	ds := store.NewDatabaseStore(pool, p2Key)
	id, err := ds.Create(ctx, store.DatabaseInput{
		Name: "sidecar-a", Host: "localhost", Port: 5432, DatabaseName: "app",
		Username: "user", Password: "fixture", SSLMode: "disable",
		TrustLevel: "observation", ExecutionMode: "approval",
	}, 0)
	if err != nil || id <= 0 {
		t.Fatalf("create: id %d err %v", id, err)
	}
	return &DatabaseDeps{Store: ds}, id
}

func removalRequest(d *DatabaseDeps, id int, keys ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("DELETE", "/api/v1/databases/managed/"+strconv.Itoa(id), nil)
	r.SetPathValue("id", strconv.Itoa(id))
	for _, k := range keys {
		r.Header.Add("If-Match", k)
	}
	w := httptest.NewRecorder()
	deleteManagedDBHandler(d)(w, r)
	return w
}

func removalKeyFromList(t *testing.T, d *DatabaseDeps, id int) string {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/databases/managed", nil)
	w := httptest.NewRecorder()
	listManagedDBHandler(d)(w, r)
	var rows struct {
		Databases []struct {
			ID  int    `json:"id"`
			Key string `json:"removal_key"`
		} `json:"databases"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list: HTTP %d err %v", w.Code, err)
	}
	for _, row := range rows.Databases {
		if row.ID == id && regexp.MustCompile("^[0-9a-f]{64}$").MatchString(row.Key) {
			return strconv.Quote(row.Key)
		}
	}
	t.Fatal("managed list lacks a removal key for the selected registration")
	return ""
}

func TestRemovalRefusesInvalidMatch(t *testing.T) {
	for _, keys := range [][]string{{""}, {"*"}, {"W/\"old\""},
		{strconv.Quote(strings.Repeat("0", 64))}, {"\"x\"", "\"y\""}} {
		d, id := removalFixture(t)
		if got := removalRequest(d, id, keys...).Code; got != http.StatusPreconditionFailed {
			t.Errorf("keys %v: got HTTP %d, want 412", keys, got)
		}
		if row, err := d.Store.Get(t.Context(), id); err != nil || row.Name != "sidecar-a" {
			t.Errorf("registration lost despite invalid header: %v", err)
		}
	}
}

func TestRemovalRequiresSameEndpointAndRevision(t *testing.T) {
	d, id := removalFixture(t)
	key := removalKeyFromList(t, d, id)
	pool, ctx := phase2RequireDB(t)
	// Same timestamp and database name, moved to a new host.
	_, err := pool.Exec(ctx, "UPDATE sage.databases SET host=$2 WHERE id=$1", id, "replacement")
	if err != nil {
		t.Fatal(err)
	}
	fresh := removalKeyFromList(t, d, id)
	refusal := removalRequest(d, id, key)
	if key == fresh || refusal.Code != http.StatusPreconditionFailed {
		t.Fatal("stale endpoint accepted")
	}
	var problem map[string]string
	err = json.Unmarshal(refusal.Body.Bytes(), &problem)
	if err != nil || len(problem) != 4 || problem["error"] != store.ErrRemovalChanged.Error() ||
		problem["code"] != "target_changed" || problem["fix"] != problems["target_changed"].fix ||
		!problemRefPattern.MatchString(problem["ref"]) {
		t.Fatalf("wrong stale response: %v %v", problem, err)
	}
	if removalRequest(d, id, fresh, fresh).Code != 412 {
		t.Fatal("duplicate key accepted")
	}
	_, err = pool.Exec(ctx, "UPDATE sage.databases SET updated_at=updated_at+'1s' WHERE id=$1", id)
	if err != nil {
		t.Fatal(err)
	}
	if removalRequest(d, id, fresh).Code != 412 {
		t.Fatal("stale revision accepted")
	}
	w := removalRequest(d, id, removalKeyFromList(t, d, id))
	var ack struct {
		ID int
		OK bool
	}
	if json.Unmarshal(w.Body.Bytes(), &ack) != nil || w.Code != 200 || !ack.OK || ack.ID != id {
		t.Fatalf("removal receipt invalid for %d: HTTP %d", id, w.Code)
	}
	if got := removalRequest(d, id, fresh).Code; got != 404 {
		t.Fatalf("replay: HTTP %d", got)
	}
}

func TestRemovalReadErrorIsNotAbsence(t *testing.T) {
	d, id := removalFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, "DELETE", "/", nil)
	r.SetPathValue("id", fmt.Sprint(id))
	w := httptest.NewRecorder()
	deleteManagedDBHandler(d)(w, r)
	if w.Code != 500 {
		t.Fatalf("canceled removal misreported as HTTP %d", w.Code)
	}
	if row, err := d.Store.Get(t.Context(), id); err != nil || row.Name != "sidecar-a" {
		t.Fatalf("registration lost: %v", err)
	}
}
