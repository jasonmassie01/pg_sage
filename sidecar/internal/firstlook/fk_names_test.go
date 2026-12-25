package firstlook

import (
	"fmt"
	"strings"
	"testing"
)

// Snapshot-only naming. TestSuggestedSQLRunsForKeywordNames exercises actual PostgreSQL.
func TestFirstLookFKNames(t *testing.T) {
	fk := ForeignKey{Schema: "s", Table: "child", Name: "points", ColumnNames: []string{"a"},
		Columns: []int16{1}, TableOID: 11}
	indexes := []Index{{Schema: "t", Name: "child_a_fk_idx"}}
	for i := 1; i <= 10; i++ {
		rows := UnindexedForeignKeys([]ForeignKey{fk}, indexes, 0)
		if len(rows) != 1 {
			t.Fatalf("round %d: %+v", i, rows)
		}
		if i == 10 {
			if rows[0].SuggestedSQL != "" || !strings.Contains(rows[0].Caveat, "name") {
				t.Fatalf("exhaustion: %+v", rows[0])
			}
			break
		}
		n := "child_a_fk_idx"
		if i > 1 {
			n += fmt.Sprintf("_%d", i)
		}
		if want := "CREATE INDEX CONCURRENTLY " + n + " ON s.child (a);"; rows[0].SuggestedSQL != want {
			t.Fatalf("got %q want %q", rows[0].SuggestedSQL, want)
		}
		indexes = append(indexes, Index{Schema: "s", Name: n})
	}
}
