package rolegrants

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/catalogread"
)

// TableRead distinguishes permissions, policy, and a planner without statistics.
// Totals include every table. The detail lists are bounded, largest tables first.
type TableRead struct {
	Role                                string
	Version                             int
	Inherit, Replica                    bool
	Total, Readable, Missing, Hidden    int
	NoSelect, RowSecurity, NeverStudied []TableRef
	Schemas, Owners                     []string
}

const tableReadCap = 1000

type TableRef struct {
	OID                 uint32
	Schema, Name, Owner string
	Usage, Select       bool
}

const tableAccessSQL = `/* pg_sage grants */ SELECT c.oid,n.nspname,c.relname,r.rolname,
 pg_catalog.has_schema_privilege(n.oid,'USAGE'),
 pg_catalog.has_table_privilege(c.oid,'SELECT'),
 c.relrowsecurity AND pg_catalog.row_security_active(c.oid)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
JOIN pg_catalog.pg_roles r ON r.oid=c.relowner
WHERE c.relkind IN ('r','p','m') AND c.relpersistence<>'t'
 AND n.nspname NOT IN ('pg_catalog','information_schema','sage')
 AND n.nspname !~ '^pg_(toast|temp)'
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d
 WHERE d.classid='pg_catalog.pg_class'::pg_catalog.regclass
 AND d.objid=c.oid AND d.deptype='e')
ORDER BY c.relpages DESC,c.oid`

const readStatisticsSQL = `/* pg_sage grants */ SELECT DISTINCT c.oid
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
JOIN pg_catalog.pg_stats s ON s.schemaname=n.nspname AND s.tablename=c.relname
 AND s.inherited=(c.relkind='p')
 WHERE c.oid=ANY($1::oid[])`

// CheckTableRead only tests access. It never executes the generated script.
func CheckTableRead(ctx context.Context, pool *pgxpool.Pool) (TableRead, error) {
	if pool == nil {
		return TableRead{}, ErrNoPool
	}
	q := catalogread.New(pool, catalogread.Default())
	var out TableRead
	const roleSQL = `/* pg_sage grants */ SELECT current_user,rolinherit,
 pg_catalog.current_setting('server_version_num')::int,pg_catalog.pg_is_in_recovery()
 FROM pg_catalog.pg_roles WHERE rolname=current_user`
	err := q.QueryRow(ctx, roleSQL).Scan(&out.Role, &out.Inherit, &out.Version, &out.Replica)
	if err != nil {
		return TableRead{}, fmt.Errorf("read login role: %w", err)
	}
	sample, err := out.listTables(ctx, q)
	if err != nil {
		return TableRead{}, fmt.Errorf("read table access: %w", err)
	}
	if len(sample) > 0 {
		if err = out.readPresence(ctx, q, sample); err != nil {
			return TableRead{}, fmt.Errorf("read visible statistics: %w", err)
		}
	}
	return out, nil
}

func (out *TableRead) listTables(ctx context.Context, q catalogread.Reader) ([]TableRef, error) {
	rows, err := q.Query(ctx, tableAccessSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	schemas, owners := map[string]bool{}, map[string]bool{}
	var sample []TableRef
	for rows.Next() {
		var t TableRef
		var restricted bool
		if err = rows.Scan(&t.OID, &t.Schema, &t.Name, &t.Owner, &t.Usage, &t.Select, &restricted); err != nil {
			return nil, err
		}
		out.Total++
		switch {
		case !t.Select || !t.Usage:
			out.Missing++
			if len(out.NoSelect) < tableReadCap {
				out.NoSelect = append(out.NoSelect, t)
				schemas[t.Schema], owners[t.Owner] = true, true
			}
		case restricted:
			out.Hidden++
			if len(out.RowSecurity) < tableReadCap {
				out.RowSecurity = append(out.RowSecurity, t)
			}
		default:
			out.Readable++
			if len(sample) < tableReadCap {
				sample = append(sample, t)
			}
		}
	}
	for s := range schemas {
		out.Schemas = append(out.Schemas, s)
	}
	for o := range owners {
		out.Owners = append(out.Owners, o)
	}
	sort.Strings(out.Schemas)
	sort.Strings(out.Owners)
	return sample, rows.Err()
}

func (out *TableRead) readPresence(ctx context.Context, q catalogread.Reader, tables []TableRef) error {
	ids := make([]uint32, len(tables))
	for i, t := range tables {
		ids[i] = t.OID
	}
	rows, err := q.Query(ctx, readStatisticsSQL, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	present := make(map[uint32]bool)
	for rows.Next() {
		var id uint32
		if err = rows.Scan(&id); err != nil {
			return err
		}
		present[id] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, t := range tables {
		if !present[t.OID] {
			out.NeverStudied = append(out.NeverStudied, t)
		}
	}
	return nil
}
