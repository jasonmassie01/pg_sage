//go:build cgo

package sqlast

import "testing"

// Existing public read fingerprints from the v6.2.2 parser. The local parser is
// stateless. This runs concurrently with the DDL reader regression corpus.
func TestReader19ReadIdentity(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]string{
		"select x.id from a.x as x where x.id=2": "9a902c13e21d8d4e",
		"select id from a.x where id=1":          "f15ddf66389192b7",
		"select id from b.x where id=1":          "86eedf6327764fc1",
		"select * from a.partition_202512":       "1915ef5d8735a545",
		"select * from a.partition_202612":       "1915ef5d8735a545",
	} {
		q, err := InspectBrokeredRead(sql)
		if err != nil || q.Fingerprint != want {
			t.Errorf("%s fingerprint %q, want %q, error=%v", sql, q.Fingerprint, want, err)
		}
	}
	for _, sql := range []string{"REPACK t", "COPY t FROM STDIN",
		"INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT RETURNING id"} {
		if q, err := InspectBrokeredRead(sql); err == nil || q.Canonical != "" {
			t.Errorf("non-read admitted: %q %+v %v", sql, q, err)
		}
	}
}
