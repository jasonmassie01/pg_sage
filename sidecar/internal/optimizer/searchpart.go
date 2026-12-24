package optimizer

import (
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/sqltoken"
	"github.com/pg-sage/sidecar/internal/workload"
)

// SearchPart derives the read we can plan without write permission. The
// original text and the rewritten read must each be a single statement.
func SearchPart(query string) (string, bool) {
	scanned, err := sqlast.ScanSQL(query)
	if err != nil || scanned.Statements != 1 {
		return "", false
	}
	ts := sqltoken.Tokenize(query)
	for len(ts) > 0 && ts[len(ts)-1].Text == ";" {
		ts = ts[:len(ts)-1]
	}
	if len(ts) == 0 || ts[0].Quoted {
		return "", false
	}
	var out string
	switch ts[0].Text {
	case "select", "table", "values", "with":
		if ok, read := workload.Plannable(query); !ok || !read {
			return "", false
		}
		end := topKeyword(ts, "for")
		if end < len(ts) && (end+1 == len(ts) ||
			!strings.Contains(" update share no key ", " "+ts[end+1].Text+" ")) {
			return "", false
		}
		out = query[:ts[end-1].End]
	case "update", "delete":
		out = targetSearch(query, ts)
	default:
		return "", false
	}
	if ok, read := workload.Plannable(out); !ok || !read {
		return "", false
	}
	return denseParams(out), true
}

func topKeyword(ts []sqltoken.Token, key string) int {
	depth := 0
	for i, t := range ts {
		if t.Quoted {
			continue
		}
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
		case key:
			if depth == 0 {
				return i
			}
		}
	}
	return len(ts)
}

func targetSearch(q string, ts []sqltoken.Token) string {
	where := topKeyword(ts, "where")
	if where+1 >= len(ts) || ts[where+1].Text == "current" {
		return ""
	}
	start, end, other := 1, topKeyword(ts, "set"), topKeyword(ts, "from")
	if ts[0].Text == "delete" {
		if ts[1].Text != "from" {
			return ""
		}
		start, other = 2, topKeyword(ts, "using")
		end = min(other, where)
	}
	if end <= start || end > where || !ts[end-1].Ident {
		return ""
	}
	rel := q[ts[start].Start:ts[end-1].End]
	alias := q[ts[end-1].Start:ts[end-1].End]
	if other < where {
		if other+1 >= where {
			return ""
		}
		rel += ", " + q[ts[other+1].Start:ts[where-1].End]
	}
	ret := topKeyword(ts, "returning")
	if ret <= where+1 {
		return ""
	}
	return "SELECT " + alias + ".ctid FROM " + rel + " " + q[ts[where].Start:ts[ret-1].End]
}

func denseParams(s string) string {
	var b strings.Builder
	previous := 0
	numbers := map[string]int{}
	for _, t := range sqltoken.Tokenize(s) {
		if t.Quoted || len(t.Text) < 2 || t.Text[0] != '$' || t.Text[1] < '0' || t.Text[1] > '9' {
			continue
		}
		if numbers[t.Text] == 0 {
			numbers[t.Text] = len(numbers) + 1
		}
		b.WriteString(s[previous:t.Start])
		b.WriteString("$" + strconv.Itoa(numbers[t.Text]))
		previous = t.End
	}
	b.WriteString(s[previous:])
	return b.String()
}

func wrapsExpression(s string) bool {
	depth := 0
	for _, t := range sqltoken.Tokenize(s) {
		if t.Quoted {
			continue
		}
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 {
			return t.End == len(s)
		}
	}
	return false
}
