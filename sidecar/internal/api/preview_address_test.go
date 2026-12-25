package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/reach"
)

func TestPreviewAddressFloorAndPin(t *testing.T) {
	admin := context.WithValue(t.Context(), userContextKey, &auth.User{ID: 11, Role: "admin"})
	for _, host := range []string{"127.0.0.1", "10.2.3.4", "::1"} {
		if pinned, ok := previewAddress(admin, host); !ok || pinned != host {
			t.Fatalf("admin host %s → %q %v", host, pinned, ok)
		}
		if _, ok := previewAddress(t.Context(), host); ok {
			t.Fatalf("no admin, allowed %s", host)
		}
	}
	for _, host := range []string{"169.254.169.254", "fd00:ec2::254", "metadata", "0.0.0.0", "224.1.2.3"} {
		if pinned, ok := previewAddress(admin, host); ok || pinned != "" {
			t.Fatalf("unsafe %q", host)
		}
	}
}

func TestPreviewRequiresAHostBeforeResolvingTheAddress(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), userContextKey, &auth.User{ID: 9, Role: "admin"}))
	for _, host := range []string{"", "  "} {
		w := httptest.NewRecorder()
		q := dbCreateRequest{Host: host}
		if applyAdminPreviewHost(w, r, &q) || w.Code != 400 || q.resolvedIP != "" ||
			!strings.Contains(w.Body.String(), "Enter the database host.") {
			t.Fatalf("blank host received HTTP %d", w.Code)
		}
	}
}

func TestCredentialRefusalUsesOneSafeReason(t *testing.T) {
	err := &pgconn.PgError{Code: "28P01", Message: "password refused"}
	fail := connectionFailure(reach.Explain(err, reach.Endpoint{}))
	w := httptest.NewRecorder()
	if fail.OK || fail.Reason != "password_refused" || fail.Todo == "" ||
		!writeDatabaseInputError(w, previewError{fail}) || w.Code != 422 ||
		!strings.Contains(w.Body.String(), "password_refused") {
		t.Fatalf("%+v %s", fail, w.Body.String())
	}
}
