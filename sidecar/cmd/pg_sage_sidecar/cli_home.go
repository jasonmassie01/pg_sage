package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/pg-sage/sidecar/internal/card"
)

const homeUsage = `usage: pg_sage status [--database D] [--url U] [--json]
  Show current issues and the next step. This command makes no changes.
  Exit 0 watching or planned, 2 urgent, 1 unknown or error, 3 auth, 64 usage.`

type cliHome struct {
	State       string      `json:"state"`
	Sentence    string      `json:"sentence"`
	Note        string      `json:"note"`
	Cards       []card.Card `json:"cards"`
	TotalIssues int         `json:"total_issues"`
	Incomplete  bool        `json:"incomplete"`
	Databases   []struct {
		Name string `json:"name"`
	} `json:"databases"`
}

func runHomeStatus(ctx context.Context, args []string, env cliEnv) int {
	var f cliFlags
	fs := newFlagSet("status")
	f.register(fs)
	if code, done := parseCLIFlags(fs, args, homeUsage, statusExitUsage, env); done {
		return code
	}
	empty := false
	fs.Visit(func(key *flag.Flag) {
		if key.Name == "database" && strings.TrimSpace(f.database) == "" {
			empty = true
		}
	})
	if fs.NArg() > 0 || empty {
		return usageError(env, "status", homeUsage, statusExitUsage, "choose one database")
	}
	s, code := connect("status", f, env, statusExitAuth)
	if s == nil {
		return code
	}
	q := url.Values{}
	if f.database != "" {
		q.Set("database", f.database)
	}
	res, err := s.api.send(ctx, http.MethodGet, "/api/v1/home", q, nil)
	if err != nil {
		return s.fail(err, statusExitAuth)
	}
	var home cliHome
	if json.Unmarshal(res.raw, &home) != nil || !home.valid(f.database) {
		_, _ = fmt.Fprintln(env.stderr, "status: could not verify Home. Check the database and version.")
		return statusExitError
	}
	if f.json {
		s.printJSON(res.raw)
	} else {
		s.printHome(home)
	}
	return home.exit()
}

func (h cliHome) valid(scope string) bool {
	if h.State == "" || h.Sentence == "" || h.Cards == nil || len(h.Cards) > 4 ||
		h.TotalIssues < len(h.Cards) || h.TotalIssues > 0 && len(h.Cards) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, row := range h.Databases {
		if row.Name == "" || seen[row.Name] ||
			scope != "" && scope != "all" && scope != row.Name {
			return false
		}
		seen[row.Name] = true
	}
	for _, c := range h.Cards {
		if !seen[c.Database] || c.ID == "" || c.Title == "" {
			return false
		}
	}
	return len(seen) > 0 || h.State == "no_data"
}

func (h cliHome) exit() int {
	switch h.State {
	case "act_now":
		return statusExitNeedsPerson
	case "issues", "watching", "all_clear", "to_plan":
		if !h.Incomplete {
			return statusExitClear
		}
	}
	return statusExitError
}

// Terminal links are built locally from verified database/card IDs. Neither a
// server-provided href nor credentials or query parameters from --url are used.
func (s *cliSession) printHome(h cliHome) {
	printLine := func(value string) {
		_, _ = fmt.Fprintln(s.env.stdout, s.api.redact(terminalLine(value)))
	}
	printLine(h.Sentence)
	if h.Note != "" {
		printLine(h.Note)
	}
	if h.Incomplete {
		printLine("Some checks are incomplete. Review Issues.")
	}
	base := *s.api.base
	base.User, base.RawQuery, base.Fragment = nil, "", ""
	for _, c := range h.Cards {
		printLine(card.CLI(c, time.Local))
		q := url.Values{"database": {c.Database}, "id": {c.ID}}
		printLine("  " + strings.TrimRight(base.String(), "/") + "/#/issue?" + q.Encode())
	}
	if more := h.TotalIssues - len(h.Cards); more > 0 {
		printLine(fmt.Sprintf("See %d more in Issues.", more))
	}
}

func terminalLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}
