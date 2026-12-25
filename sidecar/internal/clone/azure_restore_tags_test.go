package clone_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

// Simulate PITR inheriting only the source tags. The transport is local to
// one test. Existing parallel restore tests cover concurrent API use.
type inheritedTagARM struct {
	t       *testing.T
	f       *azureFake
	problem string
	patches int
	reads   int
}

const azUntrustedTag = "private-tag-value"

func (a *inheritedTagARM) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	if a.patches > 0 && a.problem == "readback error" {
		writeARMError(w, http.StatusTooManyRequests, "Throttled", azUntrustedTag)
		return w.Result(), nil
	}
	if req.Method == http.MethodPatch {
		a.merge(w, req)
		return w.Result(), nil
	}
	if req.Body == nil {
		req.Body = http.NoBody
	}
	a.f.ServeHTTP(w, req)
	switch {
	case req.Method == http.MethodPut && w.Code == 202:
		source := a.f.server(azServer)
		a.f.edit(azName, func(s *fakeAZServer) { s.Tags = maps.Clone(source.Tags) })
		switch a.problem {
		case "update":
			w.Code = 200
		case "no operation":
			w.Header().Del("Azure-AsyncOperation")
			a.f.edit(azName, func(s *fakeAZServer) { s.State = "Ready" })
		}
	case strings.HasPrefix(req.URL.Path, azOpPrefix) && a.problem == "empty operation":
		w.Body.Reset()
		writeSQLJSON(w, map[string]string{})
	case strings.HasPrefix(req.URL.Path, azOpPrefix) &&
		(a.problem == "missing id" || a.problem == "wrong id"):
		w.Body.Reset()
		op := map[string]string{"status": "Succeeded"}
		if a.problem == "wrong id" {
			op["name"] = "wrong-op-1"
		}
		writeSQLJSON(w, op)
	case req.URL.Path == azServersID+azName && req.Method == http.MethodGet && w.Code == 200:
		a.describe(w)
	}
	// The recorder snapshots headers at WriteHeader. Use the actual reply
	// headers here, including the case where ARM did not return a poll URL.
	res := w.Result()
	res.Header = w.Header().Clone()
	return res, nil
}

func (a *inheritedTagARM) describe(w *httptest.ResponseRecorder) {
	s := a.f.server(azName)
	data := s.json()
	at := azNow
	if a.patches > 0 {
		a.reads++
	}
	switch a.problem {
	case "old":
		at = at.Add(-time.Second)
	case "future":
		at = at.Add(time.Second)
	case "replaced":
		if a.patches > 0 {
			at = at.Add(time.Second)
		}
	case "other region":
		data["location"] = "westus"
	case "other host":
		data["properties"].(map[string]any)["fullyQualifiedDomainName"] = "other" + azSuffix
	case "wrong tags":
		data["tags"] = map[string]string{"team": "other"}
	case "another receipt":
		data["tags"] = map[string]string{clone.AzureReceiptTag: "other"}
	case "propagation":
		if a.patches > 0 && a.reads <= 3 {
			data["tags"] = a.f.server(azServer).Tags
		}
	case "updating", "updating conflict", "updating replacement", "disabled":
		at = a.updating(data, at)
	case "conflicting receipt", "duplicate key", "changed source":
		if a.reads == 1 {
			tags := maps.Clone(s.Tags)
			switch a.problem {
			case "conflicting receipt":
				tags[clone.AzureReceiptTag] = "other"
			case "duplicate key":
				tags[strings.ToUpper(clone.AzureReceiptTag)] = azName
			case "changed source":
				tags["team"] = "another"
			}
			data["tags"] = tags
		}
	}
	if a.problem != "unknown age" {
		data["systemData"] = map[string]time.Time{"createdAt": at}
	}
	w.Body.Reset()
	writeSQLJSON(w, data)
}

func (a *inheritedTagARM) updating(data map[string]any, at time.Time) time.Time {
	if a.reads != 1 && a.reads != 2 {
		return at
	}
	props := data["properties"].(map[string]any)
	props["state"] = "Updating"
	if a.reads == 1 {
		data["tags"] = a.f.server(azServer).Tags
	}
	switch a.problem {
	case "updating conflict":
		data["tags"] = map[string]string{"team": "other"}
	case "updating replacement":
		at = at.Add(time.Second)
	case "disabled":
		props["state"] = "Disabled"
	}
	return at
}

func (a *inheritedTagARM) merge(w http.ResponseWriter, req *http.Request) {
	a.patches++
	want := azServersID + azName + "/providers/Microsoft.Resources/tags/default"
	if req.URL.Path != want || req.URL.Query().Get("api-version") != "2021-04-01" ||
		req.Header.Get("Authorization") != "Bearer "+azToken {
		a.t.Errorf("unexpected tag endpoint or authentication: %s", req.URL.Path)
	}
	var body struct {
		Operation  string
		Properties struct{ Tags map[string]string }
	}
	expiry := strconv.FormatInt(azNow.Add(195*time.Minute).Unix(), 10)
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil ||
		!strings.EqualFold(body.Operation, "merge") || len(body.Properties.Tags) != 3 ||
		body.Properties.Tags["pg-sage-created-at"] != azNow.UTC().Format(time.RFC3339Nano) ||
		body.Properties.Tags[clone.AzureReceiptTag] != azName ||
		body.Properties.Tags[clone.AzureExpiresTag] != expiry {
		a.t.Errorf("expected only receipt, expiry and server creation time, got %+v", body)
	}
	if a.problem == "permission" {
		writeARMError(w, http.StatusForbidden, "AuthorizationFailed", azUntrustedTag)
		return
	}
	if a.problem != "ignored" {
		a.f.edit(azName, func(s *fakeAZServer) {
			maps.Copy(s.Tags, body.Properties.Tags)
			if a.problem == "missing expiry" {
				delete(s.Tags, clone.AzureExpiresTag)
			}
		})
	}
	writeSQLJSON(w, body)
}

func TestAzureRestoreTagErrorsHideRemoteData(t *testing.T) {
	for problem, code := range map[string]int{"permission": 403, "readback error": 429} {
		a, p := inheritARM(t, problem)
		_, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
		var status *clone.ProviderStatusError
		if !errors.Is(err, clone.ErrCloneLeftBehind) || !errors.As(err, &status) ||
			status.StatusCode != code || strings.Contains(err.Error(), azUntrustedTag) ||
			clone.Throttled(err) != (code == 429) || a.patches != 1 || !a.f.exists(azName) {
			t.Errorf("%s: expected safe, typed error %d without deletion", problem, code)
		}
	}
}

func TestAzureRestoreTaggingRequiresExactOperationID(t *testing.T) {
	for _, problem := range []string{"wrong id", "missing id", "location only"} {
		a, p := inheritARM(t, problem)
		a.f.locationOnly = problem == "location only"
		c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
		if !errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "" || a.patches != 0 ||
			!a.f.exists(azName) || len(a.f.mutating()) != 1 {
			t.Errorf("%s: an unconfirmed operation must never claim the server", problem)
		}
	}
}

func TestAzureRestoreTagPropagation(t *testing.T) {
	a, p := inheritARM(t, "propagation")
	c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
	if err != nil || c.ID != azName || c.DSN == "" || a.patches != 1 || a.reads != 4 {
		t.Fatalf("err=%v id=%s merges=%d reads=%d", err, c.ID, a.patches, a.reads)
	}
}

func TestAzureRestoreTagUpdatingNeedsReady(t *testing.T) {
	for problem, reads := range map[string]int{"updating": 3, "updating conflict": 1,
		"updating replacement": 1, "disabled": 1} {
		a, p := inheritARM(t, problem)
		c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
		if a.patches != 1 || a.reads != reads ||
			(reads == 3 && (err != nil || c.ID != azName || c.DSN == "")) ||
			(reads == 1 && (!errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "")) {
			t.Errorf("%s reads=%d patches=%d err=%v", problem, a.reads, a.patches, err)
		}
	}
}

func TestAzureRestoreTagPropagationRejectsConflictsImmediately(t *testing.T) {
	for _, problem := range []string{"conflicting receipt", "duplicate key", "changed source",
		"missing expiry", "replaced"} {
		a, p := inheritARM(t, problem)
		c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
		if !errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "" || a.reads != 1 ||
			a.patches != 1 || len(a.f.mutating()) != 1 {
			t.Errorf("%s: err=%v merges=%d reads=%d", problem, err, a.patches, a.reads)
		}
	}
}

func TestAzureRestoreTagPropagationIsBounded(t *testing.T) {
	a, p := inheritARM(t, "ignored")
	c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
	if !errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "" ||
		a.patches != 1 || a.reads < 2 || a.reads > 16 || len(a.f.mutating()) != 1 {
		t.Fatalf("err=%v merges=%d reads=%d", err, a.patches, a.reads)
	}
}

func TestAzureRestoreTagMismatchHidesForeignReceipt(t *testing.T) {
	f, base := newAzureFake(t)
	p := newAzureProvider(t, base, nil)
	f.put1(fakeAZServer{Name: azName, State: "Ready",
		Tags: map[string]string{clone.AzureReceiptTag: azUntrustedTag}})
	_, found, findErr := p.FindByName(t.Context(), azName)
	destroyErr := p.Destroy(t.Context(), clone.Clone{ID: azName})
	if found || !errors.Is(findErr, clone.ErrCloneLeftBehind) ||
		!errors.Is(destroyErr, clone.ErrInvalidAzureRestoreConfig) ||
		strings.Contains(findErr.Error(), azUntrustedTag) ||
		strings.Contains(destroyErr.Error(), azUntrustedTag) || len(f.mutating()) != 0 {
		t.Fatal("foreign receipt must remain untouched and absent from diagnostics")
	}
}

func inheritARM(t *testing.T, problem string) (*inheritedTagARM, *clone.SnapshotProvider) {
	t.Helper()
	f, base := newAzureFake(t)
	a := &inheritedTagARM{t: t, f: f, problem: problem}
	if problem == "source ownership" {
		f.edit(azServer, func(s *fakeAZServer) {
			s.Tags[strings.ToUpper(clone.AzureReceiptTag)] = "another"
		})
	}
	p := newAzureProvider(t, base, func(cfg *clone.AzureRestoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: a}
	})
	return a, p
}

func TestAzureRestoreInheritedTagsVerifiedBeforeUse(t *testing.T) {
	a, p := inheritARM(t, "")
	c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
	if err != nil || c.ID != azName || c.DSN == "" || a.patches != 1 || a.reads == 0 {
		t.Fatalf("create: id=%s err=%v patches=%d reads=%d", c.ID, err, a.patches, a.reads)
	}
	if a.f.server(azName).Tags["team"] != "shop" || len(a.f.server(azServer).Tags) != 1 {
		t.Fatal("tag merge modified production or lost a source tag")
	}
	if id, found, err := p.FindByName(t.Context(), azName); err != nil || !found || id != azName {
		t.Fatalf("find: %s %v %v", id, found, err)
	}
	if err := p.Destroy(t.Context(), c); err != nil || a.f.exists(azName) || !a.f.exists(azServer) {
		t.Fatalf("destroy did not remove only the clone: %v", err)
	}
}

func TestAzureRestoreInheritedTagsFailClosed(t *testing.T) {
	for problem, want := range map[string]int{
		"update": 0, "no operation": 0, "empty operation": 0, "unknown age": 0, "old": 0,
		"future": 0, "other host": 0, "other region": 0, "wrong tags": 0,
		"another receipt": 0, "source ownership": 0, "permission": 1,
		"ignored": 1, "missing expiry": 1, "replaced": 1,
	} {
		t.Run(problem, func(t *testing.T) {
			a, p := inheritARM(t, problem)
			c, err := p.Create(t.Context(), clone.CloneSpec{ResourceName: azName})
			if !errors.Is(err, clone.ErrCloneLeftBehind) || c.DSN != "" || a.patches != want ||
				!a.f.exists(azName) || !a.f.exists(azServer) || len(a.f.mutating()) != 1 {
				t.Fatalf("err=%v patches=%d changes=%v", err, a.patches, a.f.mutating())
			}
			if problem == "permission" && (!errors.Is(err, clone.ErrAzurePermission) ||
				!strings.Contains(err.Error(), "Microsoft.Resources/tags/write")) {
				t.Errorf("missing tag permission diagnosis: %v", err)
			}
		})
	}
}
