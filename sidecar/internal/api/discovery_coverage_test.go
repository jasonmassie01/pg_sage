package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

const observeURL = "/api/v1/databases/discovered?view=coverage"

func observeMux(t *testing.T) (*pgxpool.Pool, http.Handler, *fleet.DatabaseManager) {
	t.Helper()
	p := planDB(t, "observe_coverage")
	mgr := fleet.NewManager(config.DefaultConfig())
	mux := http.NewServeMux()
	registerDiscoveredRoutes(mux, &DatabaseDeps{Fleet: mgr, Discovery: store.NewDiscoveryStore(p)})
	return p, mux, mgr
}

func observeSeed(t *testing.T, p *pgxpool.Pool, n int) {
	t.Helper()
	_, err := p.Exec(t.Context(), `INSERT INTO sage.databases
		(id,name,host,port,database_name,username,password_enc,tier,enabled,discovered_source,
		 owner,expires_at,trust_level,execution_mode,created_at,updated_at)
		SELECT g,'member-' || g,'never-open.invalid',5432,'same_db','private-user',
		 '\x00'::bytea,'observe_only',true,'origin-' || g,'current-team',now()+interval '3 days',
		 'observation','approval',now()-interval '60 days',now()-interval '60 days'
		FROM generate_series(1,$1::int) g`, n)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Exec(t.Context(), `INSERT INTO sage.discovered_databases
		(id,source,external_id,host,port,dbname,owner,status,database_id,first_seen,last_seen,
		 creator,set_name,enrolled_at,baseline_at,last_error)
		SELECT 9007199254740992+id,discovered_source,'external-' || id,host,port,database_name,
		 'old-owner','enrolled',id,created_at,now(),'agent:builder','agent-created',created_at,
		 created_at+interval '2 hours','PRIVATE FAILURE' FROM sage.databases`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Exec(t.Context(), `INSERT INTO sage.observe_sweeps
		(database_id,round_id,swept_at,status,error,grade)
		SELECT id,1,now()-interval '1 minute','ok','PRIVATE ERROR',
		 jsonb_build_object('exposure_findings',id % 3,'exposure_total',7,
		  'exposure_complete',7,'secret','PRIVATE GRADE',
		  'checks', jsonb_build_array('PRIVATE CHECK DETAIL')) FROM sage.databases`)
	if err != nil {
		t.Fatal(err)
	}
}

func coverageGet(t *testing.T, h http.Handler, extra string) fleet.ObserveInventory {
	t.Helper()
	r := withUser(httptest.NewRequest(http.MethodGet, observeURL+extra, nil), testAdminUser())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	body := w.Body.String()
	for _, secret := range []string{"PRIVATE", "old-owner", "password_enc", "private-user",
		"never-open", "external-", `"checks":`, `"grade":`, "last_error", "://"} {
		if strings.Contains(body, secret) {
			t.Fatalf("exposed %q", secret)
		}
	}
	var got fleet.ObserveInventory
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Members == nil ||
		!strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("coverage %d, bytes %d", w.Code, len(body))
	}
	return got
}

func TestDiscoveryCoverageInventoryOverTheLegacyPage(t *testing.T) {
	p, mux, m := observeMux(t)
	observeSeed(t, p, 2000)
	r := coverageGet(t, mux, "")
	if r.Partial || r.Truncated || len(r.Members) != 2000 || r.IntervalSeconds != 900 ||
		r.StaleAfterSeconds != 1800 || r.AsOf.IsZero() || m.InstanceCount() != 0 {
		t.Fatalf("inventory size %d partial=%t cut=%t instances=%d", len(r.Members),
			r.Partial, r.Truncated, m.InstanceCount())
	}
	first, last := r.Members[0], r.Members[1999]
	if first.RegistrationID != "1" || first.DiscoveryID != "9007199254740993" ||
		last.RegistrationID != "2000" || last.DiscoveryID != "9007199254742992" ||
		last.Source != "origin-2000" || last.Owner != "current-team" || last.Creator != "agent:builder" ||
		last.BaselineAt == nil || last.ExposureFindings == nil || *last.ExposureFindings != 2 {
		t.Fatalf("lost provenance or identity: %+v", last)
	}
	one := coverageGet(t, mux, "&registration_id=2000")
	if len(one.Members) != 1 || one.Members[0].DiscoveryID != last.DiscoveryID {
		t.Fatalf("wrong registration: %+v", one)
	}
	code, _, body := inboxGet(t, mux, "/api/v1/databases/discovered", testAdminUser())
	if code != 200 || !strings.Contains(body, `"id_text":"9007199254740993"`) ||
		!strings.Contains(body, `"database_id_text":"1"`) {
		t.Errorf("default discovery list lacks exact references: %d", code)
	}
}

func TestDiscoveryCoverageScopeFailuresAndIdentity(t *testing.T) {
	p, mux, _ := observeMux(t)
	observeSeed(t, p, 3)
	for _, tc := range []struct {
		u    *auth.User
		want int
	}{{nil, 401}, {testViewerUser(), 403},
		{dbOperator(2), 403}} {
		code, _, body := inboxGet(t, mux, observeURL, tc.u)
		if code != tc.want || strings.Contains(body, "member-") {
			t.Fatalf("unauthorized response %d", code)
		}
	}
	for _, bad := range []string{"&registration_id=-1", "&registration_id=3&registration_id=1",
		"&registration_id=2147483648", "&registration_id=1%20OR%201=1", "&registration_id=0",
		"&database=member-1", "&view=coverage", "&limit=99999"} {
		if code, _, _ := inboxGet(t, mux, observeURL+bad, testAdminUser()); code != 400 {
			t.Errorf("bad scope %s returned %d", bad, code)
		}
	}
	if code, _, _ := inboxGet(t, mux, observeURL+"&registration_id=42", testAdminUser()); code != 404 {
		t.Errorf("unknown registration status %d", code)
	}
	_, err := p.Exec(t.Context(), `UPDATE sage.databases SET host='replacement' WHERE id=2`)
	if err != nil {
		t.Fatal(err)
	}
	got := coverageGet(t, mux, "&registration_id=2")
	if !got.Partial || len(got.Members) != 1 || got.Members[0].Status != "identity_mismatch" ||
		got.Members[0].DiscoveryID != "" || got.Members[0].ExposureFindings != nil {
		t.Fatalf("wrong member could be adopted: %+v", got)
	}
	_, err = p.Exec(t.Context(), "ALTER TABLE sage.observe_sweeps RENAME TO hidden_sweeps")
	if err != nil {
		t.Fatal(err)
	}
	code, _, body := inboxGet(t, mux, observeURL, testAdminUser())
	if code != 503 || strings.Contains(body, "SQLSTATE") || strings.Contains(body, "sage.") {
		t.Fatalf("metadata outage %d %s", code, body)
	}
}

func TestDiscoveryCoverageAttentionIsAdminOnly(t *testing.T) {
	p, _, m := observeMux(t)
	observeSeed(t, p, 2)
	ctxFor := func(user *auth.User) context.Context {
		return withUser(httptest.NewRequest(http.MethodGet, observeURL, nil), user).Context()
	}
	admin := ctxFor(testAdminUser())
	for _, ctx := range []context.Context{context.Background(), ctxFor(testViewerUser()),
		ctxFor(dbOperator(2)),
		context.WithValue(admin, visibleDatabasesKey, map[string]bool{"other": true})} {
		if src := observeAttentionSource(ctx, m); src != nil {
			t.Fatal("non-admin or filtered caller given fleet-wide attention")
		}
	}
	src := observeAttentionSource(admin, m)
	if src == nil {
		t.Fatal("configured fleet missing source")
	}
	items, err := src.List(admin, "")
	if err != nil || len(items) != 2 || items[0].Attention == nil ||
		items[0].Attention.Category != "observe_only" || items[0].Attention.RegistrationID == "" ||
		!strings.HasSuffix(items[0].Href, "registration_id="+items[0].Attention.RegistrationID) {
		t.Fatalf("source missed exact identity: %+v %v", items, err)
	}
	_, err = p.Exec(t.Context(), `UPDATE sage.databases SET enabled=false WHERE id=1`)
	if err != nil {
		t.Fatal(err)
	}
	items, err = src.List(admin, "")
	if err != nil || len(items) != 1 || items[0].Attention.RegistrationID != "2" {
		t.Fatalf("disabled member still actionable: %+v %v", items, err)
	}
	ctx, cancel := context.WithTimeout(admin, time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	if _, err = src.List(ctx, ""); err == nil {
		t.Fatal("aborted read certified a clear fleet")
	}
}

func TestDiscoveryCoverageTruncationAndExactOutsidePage(t *testing.T) {
	p, mux, _ := observeMux(t)
	observeSeed(t, p, 2051)
	_, err := p.Exec(t.Context(), `UPDATE sage.databases SET enabled=false WHERE id=1`)
	if err != nil {
		t.Fatal(err)
	}
	all := coverageGet(t, mux, "")
	if len(all.Members) != 2050 || !all.Truncated || !all.Partial ||
		all.Members[0].RegistrationID != "2" || all.Members[2049].RegistrationID != "2051" {
		t.Fatalf("page lost active registrations: %d %t", len(all.Members), all.Truncated)
	}
	exact := coverageGet(t, mux, "&registration_id=1")
	if len(exact.Members) != 1 || exact.Truncated || exact.Members[0].Status != "disabled" ||
		exact.Members[0].RegistrationID != "1" {
		t.Fatalf("disabled registration lost: %+v", exact)
	}
}

func TestDiscoveryCoverageStaleCensusNeverTargetsReplacement(t *testing.T) {
	p, mux, _ := observeMux(t)
	observeSeed(t, p, 3)
	_, err := p.Exec(t.Context(), `
		WITH latest AS (
		 INSERT INTO sage.sprawl_census_runs (period,run_at,finished_at)
		 VALUES ('2025-01-01',now()-interval '1 day',now()-interval '1 hour')
		 RETURNING id, run_at)
		INSERT INTO sage.sprawl_census(run_id,run_at,database_key,kind,status,proposal)
		SELECT latest.id,run_at,m.name,m.tier,'measured','PRIVATE TTL'
		FROM latest CROSS JOIN sage.databases m;
		UPDATE sage.databases SET created_at=now(),updated_at=now() WHERE id=1;
		UPDATE sage.databases SET updated_at=now() WHERE id=2`)
	if err != nil {
		t.Fatal(err)
	}
	r := coverageGet(t, mux, "")
	if len(r.Members) != 3 || r.Members[0].TTLReview || r.Members[1].TTLReview ||
		!r.Members[2].TTLReview || r.Members[2].NextAction != "review_ttl" {
		t.Fatalf("proposal attached to a replaced or changed member: %+v", r.Members)
	}
	_, err = p.Exec(t.Context(), `INSERT INTO sage.sprawl_census_runs (period,run_at,finished_at)
		VALUES ('2025-02-01',now(),now())`)
	if err != nil {
		t.Fatal(err)
	}
	if r = coverageGet(t, mux, "&registration_id=3"); r.Members[0].TTLReview {
		t.Fatal("retired proposal reappeared")
	}
}

func TestDiscoveryCoverageWithholdsUnsafeMetadata(t *testing.T) {
	p, mux, _ := observeMux(t)
	observeSeed(t, p, 3)
	_, err := p.Exec(t.Context(), `
	 UPDATE sage.databases SET owner='password=PRIVATE' WHERE id=1;
	 UPDATE sage.discovered_databases SET creator='postgresql://PRIVATE',set_name=repeat('x',2048)
	 WHERE database_id=1;
	 UPDATE sage.discovered_databases SET database_id=2 WHERE database_id=3;
	 UPDATE sage.observe_sweeps SET grade='{"exposure_findings":"PRIVATE"}' WHERE database_id=1`)
	if err != nil {
		t.Fatal(err)
	}
	r := coverageGet(t, mux, "")
	if !r.Partial || len(r.Members) != 3 || r.Members[0].Status != "unknown" ||
		r.Members[0].ExposureFindings != nil || len(r.Members[0].SetName) > 256 ||
		r.Members[1].Status != "identity_mismatch" || r.Members[2].Status != "identity_mismatch" {
		t.Fatalf("unsafe registration links or malformed evidence: %+v", r.Members)
	}
	req := withUser(httptest.NewRequest("GET", observeURL, nil), testAdminUser())
	ctx := context.WithValue(req.Context(), visibleDatabasesKey, map[string]bool{"member-1": true})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req.WithContext(ctx))
	if w.Code != 403 || strings.Contains(w.Body.String(), "member-") {
		t.Fatalf("scope leaked registration names: %d", w.Code)
	}
}

func TestDiscoveryCoverageAttentionCountsKnownExceptions(t *testing.T) {
	p, _, m := observeMux(t)
	observeSeed(t, p, 7)
	_, err := p.Exec(t.Context(), `
	 UPDATE sage.observe_sweeps SET status='failed' WHERE database_id=1;
	 UPDATE sage.observe_sweeps SET status='unreachable' WHERE database_id=2;
	 UPDATE sage.observe_sweeps SET swept_at=now()-interval '1 hour' WHERE database_id=3;
	 DELETE FROM sage.observe_sweeps WHERE database_id IN (4,5);
	 UPDATE sage.databases SET created_at=now() WHERE id=4;
	 UPDATE sage.databases SET expires_at=now()-interval '1 hour' WHERE id=6;
	 UPDATE sage.observe_sweeps SET grade='{}'::jsonb WHERE database_id=7`)
	if err != nil {
		t.Fatal(err)
	}
	admin := withUser(httptest.NewRequest("GET", observeURL, nil), testAdminUser()).Context()
	src := observeAttentionSource(admin, m)
	items, err := src.List(admin, "")
	want := map[string]string{"1": "inspect_sweep", "2": "restore_access", "3": "inspect_sweep",
		"5": "inspect_sweep", "6": "review_ttl", "7": "check_coverage"}
	if err != nil || len(items) != len(want) {
		t.Fatalf("known work counted as truncated or omitted: %d, %v", len(items), err)
	}
	for _, item := range items {
		a := item.Attention
		if a == nil || want[a.RegistrationID] != a.Task || a.Task == "" || item.Actionable {
			t.Fatalf("failed or overdue work mislabeled: %+v", a)
		}
		delete(want, a.RegistrationID)
	}
	if len(want) > 0 {
		t.Fatalf("missing %v", want)
	}
	for _, ctx := range []context.Context{context.Background(),
		context.WithValue(admin, visibleDatabasesKey, map[string]bool{"member-1": true})} {
		if i, e := src.List(ctx, ""); len(i) != 0 || e == nil {
			t.Fatal("authorization changed mid-read")
		}
	}
}

func TestDiscoveryCoverageDefaultListWithholdsDiagnostics(t *testing.T) {
	p, h, _ := observeMux(t)
	observeSeed(t, p, 1)
	st := store.NewDiscoveryStore(p)
	if err := st.RecordSourceRun(t.Context(), "origin-1", 0,
		errors.New("PRIVATE SOURCE ERROR"), time.Now()); err != nil {
		t.Fatal(err)
	}
	code, _, body := inboxGet(t, h, "/api/v1/databases/discovered", testAdminUser())
	if code != 200 || strings.Contains(body, "PRIVATE") ||
		strings.Count(body, "Discovery failed.") != 2 ||
		!strings.Contains(body, `"id_text":"9007199254740993"`) {
		t.Fatalf("source or row diagnostics lost their safe summary: status %d", code)
	}
}
