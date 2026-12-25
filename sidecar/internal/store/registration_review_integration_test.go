//go:build integration

package store

import (
	"errors"
	"testing"
)

// A second replica can change the credential while a slow preview is open.
// Never reuse that credential for an endpoint the replica did not approve.
func TestRegistrationPreviewCannotOverwriteNewerEndpoint(t *testing.T) {
	pool, ctx := requireDBWithClean(t)
	s := NewDatabaseStore(pool, rotationKeyA)
	in := validInput()
	id := mustCreate(t, s, in)
	old, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	in.Host = "new-host"
	if err := s.UpdateReviewed(ctx, *old, in); err != nil {
		t.Fatal(err)
	}
	in.Host = "old-form"
	if err := s.UpdateReviewed(ctx, *old, in); !errors.Is(err, ErrRemovalChanged) {
		t.Fatalf("stale edit accepted: %v", err)
	}
	got, err := s.Get(ctx, id)
	if err != nil || got.Host != "new-host" {
		t.Fatalf("registration changed: %+v %v", got, err)
	}
}
