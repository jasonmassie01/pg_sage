package api

import (
	"github.com/pg-sage/sidecar/internal/store"
	"testing"
)

func TestDestinationChangeNeedsBothPasswords(t *testing.T) {
	rec := store.DatabaseRecord{Host: "shop", Port: 5432, Username: "look", SSLMode: "require",
		DatabaseName: "shop", ActionUsername: "fix"}
	req := dbCreateRequest{Host: "shop", Port: 5432, Username: "look", SSLMode: "require",
		DatabaseName: "shop"}
	if got := credentialProblem(req, rec, true); got != "" {
		t.Fatalf("same destination %q", got)
	}
	for _, change := range []func(*dbCreateRequest){
		func(q *dbCreateRequest) { q.Host = "other" },
		func(q *dbCreateRequest) { q.Port = 6543 },
		func(q *dbCreateRequest) { q.DatabaseName = "other" },
		func(q *dbCreateRequest) { q.SSLMode = "disable" },
	} {
		edit := req
		change(&edit)
		if credentialProblem(edit, rec, false) == "" {
			t.Fatal("preview sent an old password")
		}
		edit.Password = "new"
		if credentialProblem(edit, rec, true) == "" {
			t.Fatal("saved action password moved to new target")
		}
		edit.ActionUsername = &rec.ActionUsername
		edit.ActionPassword = "supplied"
		if got := credentialProblem(edit, rec, true); got != "" {
			t.Fatalf("fresh credentials: %q", got)
		}
	}
}
