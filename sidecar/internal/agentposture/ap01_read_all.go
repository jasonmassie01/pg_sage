package agentposture

import (
	"context"
	"fmt"

	"github.com/pg-sage/sidecar/internal/agentguard/classify"
)

const maxExposureColumns = 50000

// No row data, object comments, column names or examples leave this scan.
var readAllSQL = Statement("AP-01", `SELECT c.oid, coalesce(a.attname::text,''),
 coalesce(pg_catalog.format_type(a.atttypid,a.atttypmod),'')
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid
 LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 WHERE c.relkind IN ('r','p','f') AND `+apbUserSchemas+`
 LIMIT $1`)

func readAllExposure(ctx context.Context, in Input) (string, error) {
	rows, err := in.Q.Query(ctx, readAllSQL, maxExposureColumns+1)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	seen := make(map[uint32]bool)
	private, n, qualifier := 0, 0, ""
	for rows.Next() {
		if n == maxExposureColumns {
			qualifier = "at least "
			break
		}
		var col classify.Column
		if err := rows.Scan(&col.RelID, &col.Name, &col.Type); err != nil {
			return "", err
		}
		seen[col.RelID] = true
		n++
		for _, p := range classify.Suggest([]classify.Column{col}) {
			if p.Class == classify.ClassPII || p.Class == classify.ClassSecret {
				private++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Broad read access covers %s%d table(s) and %s%d likely private "+
		"columns here by name and type. Role inheritance and row policies can limit actual reads.",
		qualifier, len(seen), qualifier, private), nil
}
