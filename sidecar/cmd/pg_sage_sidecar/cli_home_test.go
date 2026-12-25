package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

const homeReplay = `{"state":"act_now","sentence":"Check urgent issues on shop.",
"databases":[{"name":"shop"}],"cards":[{"id":"incident:11","database":"shop",
"urgency":"now","title":"A request is stuck","todo":"Check the session."}],
"total_issues":1,"incomplete":false,"note":"Last checked just now."}`

func TestStatusCommandShowsExactIssueAndOnlyReadsHome(t *testing.T) {
	if commandTable()["status"] == nil {
		t.Fatal("missing status subcommand")
	}
	f := newReplay()
	f.on(t, "GET /api/v1/home?database=shop", 200, homeReplay)
	s := httptest.NewServer(f)
	defer s.Close()
	code, out, msg := runCLIAt(t, s.URL, "", "status", "--database", "shop")
	for _, text := range []string{
		"Check urgent issues on shop.", "Last checked just now.",
		"shop  Act now: A request is stuck. Check the session.",
		s.URL + "/#/issue?database=shop&id=incident%3A11",
	} {
		if code != 2 || msg != "" || !strings.Contains(out, text) {
			t.Fatalf("status %d: %q %q, missing %q", code, out, msg, text)
		}
	}
	code, out, msg = runCLIAt(t, s.URL, "", "status", "--database", "shop", "--json")
	var raw map[string]any
	if code != 2 || msg != "" || json.Unmarshal([]byte(out), &raw) != nil ||
		raw["state"] != "act_now" || raw["note"] != "Last checked just now." {
		t.Fatalf("json %d %q %q", code, out, msg)
	}
	reqs := f.requests("GET")
	if len(reqs) != 2 || reqs[0].query != "database=shop" ||
		reqs[1].query != "database=shop" || len(f.requests("POST")) != 0 {
		t.Fatalf("wrong reads: %d", len(reqs))
	}
}

func TestStatusCommandFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		desc string
		raw  string
		code int
	}{
		{"empty", "{}", 1},
		{"unknown state", strings.Replace(homeReplay, "act_now", "new_word", 1), 1},
		{"no data", strings.Replace(homeReplay, "act_now", "no_data", 1), 1},
		{"incomplete", strings.Replace(strings.Replace(homeReplay,
			"act_now", "issues", 1), "false", "true", 1), 1},
		{"wrong database", strings.Replace(homeReplay, "shop", "private", -1), 1},
		{"wrong card", strings.Replace(homeReplay, `"database":"shop"`,
			`"database":"private"`, 1), 1},
		{"unknown", strings.Replace(homeReplay, "act_now", "cant_tell", 1), 1},
		{"plan", strings.Replace(strings.Replace(homeReplay,
			"act_now", "issues", 1), `"urgency":"now"`, `"urgency":"plan","horizon":"this week"`, 1), 0},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			f := newReplay()
			f.on(t, "GET /api/v1/home", 200, tc.raw)
			s := httptest.NewServer(f)
			defer s.Close()
			code, out, msg := runCLIAt(t, s.URL, "", "status", "--database", "shop")
			if code != tc.code || strings.Contains(out+msg, "private") {
				t.Fatalf("%d %q %q", code, out, msg)
			}
		})
	}
}

func TestStatusCommandRejectsWrongUsageAndRefusedToken(t *testing.T) {
	f := newReplay()
	f.on(t, "GET /api/v1/home", 401, `{"error":"expired"}`)
	s := httptest.NewServer(f)
	defer s.Close()
	for _, bad := range [][]string{{"unexpected"}, {"--database", ""}, {"--unknown"}} {
		code, out, msg := runCLIAt(t, s.URL, "", append([]string{"status"}, bad...)...)
		if code != 64 || out != "" || !strings.Contains(msg, "usage:") {
			t.Fatalf("bad usage %d %q %q", code, out, msg)
		}
	}
	code, out, msg := runCLIAt(t, s.URL, "", "status")
	if code != 3 || out != "" || !strings.Contains(msg, "token") || len(f.requests("GET")) != 1 {
		t.Fatalf("auth %d %q %q", code, out, msg)
	}
}
