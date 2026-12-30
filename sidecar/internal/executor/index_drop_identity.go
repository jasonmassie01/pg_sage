package executor

import (
	"context"
	"fmt"
)

// observedIndexKeys are the catalog identities an unused-index finding
// records with its evidence: the usage counters belong to that one index.
var observedIndexKeys = [3]string{"database_oid", "table_oid", "drop_index_oid"}

// requireObserved refuses to drop an unused index unless detail identifies
// exactly the index the statement names now. A name is no identity: another
// index can take it over after the finding, with none of the evidence. A
// finding from before these fields were recorded is refused too; the next
// analysis replaces it.
func requireObserved(ctx context.Context, q rowQuerier, drop indexFacts,
	detail map[string]any) error {
	var database int64
	if err := q.QueryRow(ctx, `/* pg_sage executor */ SELECT oid::bigint
		FROM pg_catalog.pg_database WHERE datname = current_database()`).
		Scan(&database); err != nil {
		return fmt.Errorf("identify the database of %s: %w", drop.Name, err)
	}
	live := [3]uint32{uint32(database), drop.Table, drop.OID}
	for i, key := range observedIndexKeys {
		seen, err := evidenceOID(detail, key)
		switch {
		case err != nil:
			return err
		case seen == 0:
			return refuseDrop("This finding does not record which index pg_sage watched, so %s "+
				"stays. The next analysis checks it again.", drop.quoted())
		case seen != live[i]:
			return refuseDrop("%s is not the index that pg_sage watched, so it stays.",
				drop.quoted())
		}
	}
	return nil
}
