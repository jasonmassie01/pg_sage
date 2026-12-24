package api

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/pg-sage/sidecar/internal/findingcat"
	"github.com/pg-sage/sidecar/internal/mcp"
)

// Resolved database only. Return simple identifiers in the requested schema.
// catalog names outside the accepted grammar cannot be offered as tool input.
const whyNotNearbySQL = `/* pg_sage */SELECT c.relname::text
 FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND n.nspname NOT IN ('sage','information_schema')
 AND n.nspname !~ '^pg_' AND c.relkind IN ('r','p','v','m','f','i','I')
 AND c.relname ~ '^[A-Za-z_][A-Za-z0-9_$]{0,62}$'
 ORDER BY c.relname=$2 DESC, starts_with(c.relname,left($2,3)) DESC,
 abs(length(c.relname)-length($2)),c.relname LIMIT 100`

// A stored finding is authoritative even if its table has since disappeared.
// Only an empty answer requires a second read to distinguish a misspelling.
func checkWhyNotSubject(ctx context.Context, sel namedPool, q whyNotQuery) error {
	if _, ok := findingcat.Lookup(q.category); q.category != "" && !ok {
		var names []string
		for _, c := range findingcat.All() {
			if !c.Prefix && validWhyNotCategory(c.Name) {
				names = append(names, c.Name)
			}
		}
		return whyNotMiss("category", q.category, names)
	}
	if q.object == "" {
		return nil
	}
	base, _, attached := strings.Cut(q.object, "(")
	schema, name, _ := strings.Cut(base, ".")
	ctx, cancel := context.WithTimeout(ctx, whyNotProbeTimeout)
	defer cancel()
	rows, err := sel.pool.Query(ctx, whyNotNearbySQL, schema, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			return err
		}
		if !attached && rel == name {
			return nil
		}
		names = append(names, schema+"."+rel)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return whyNotMiss("object", q.object, names)
}

func whyNotMiss(kind, key string, names []string) error {
	distances := map[string]int{}
	for _, name := range names {
		distances[name] = whyNotDistance(key, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := names[i], names[j]
		if distances[a] != distances[b] {
			return distances[a] < distances[b]
		}
		return a < b
	})
	hint := ""
	if len(names) > 0 {
		hint = ". Similar names: " + strings.Join(names[:min(len(names), 5)], ", ")
	}
	return fmt.Errorf("%w: %s%s", mcp.ErrWhyNotSubjectNotFound, kind, hint)
}

// Accepted names are ASCII. Keep only the previous row of edit distances.
func whyNotDistance(a, b string) int {
	costs := make([]int, len(b)+1)
	for i := range costs {
		costs[i] = i
	}
	for i := range a {
		diagonal := costs[0]
		costs[0] = i + 1
		for j := range b {
			replace := diagonal
			if a[i] != b[j] {
				replace++
			}
			diagonal = costs[j+1]
			costs[j+1] = min(costs[j]+1, diagonal+1, replace)
		}
	}
	return costs[len(b)]
}
